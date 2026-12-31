package main

import (
	"errors"
	"strings"
)

// Pure Go ISO/IEC 18004 QR Code (Byte Mode, Error Correction Level L, Versions 1..15)
// for rendering scannable UTF-8 half-block QR codes in SSH terminals with zero external deps.

type qrVersionSpec struct {
	version    int
	dataBytes  int
	ecPerBlock int
	blocksG1   int
	dataG1     int
	blocksG2   int
	dataG2     int
	align      []int
}

// Level-L specifications for QR versions 1..15 (up to 520 byte payloads).
var qrSpecsL = []qrVersionSpec{
	{1, 19, 7, 1, 19, 0, 0, nil},
	{2, 34, 10, 1, 34, 0, 0, []int{6, 18}},
	{3, 55, 15, 1, 55, 0, 0, []int{6, 22}},
	{4, 80, 20, 1, 80, 0, 0, []int{6, 26}},
	{5, 108, 26, 1, 108, 0, 0, []int{6, 30}},
	{6, 136, 18, 2, 68, 0, 0, []int{6, 34}},
	{7, 156, 20, 2, 78, 0, 0, []int{6, 22, 38}},
	{8, 194, 24, 2, 97, 0, 0, []int{6, 24, 42}},
	{9, 232, 30, 2, 116, 0, 0, []int{6, 26, 46}},
	{10, 274, 18, 2, 68, 2, 69, []int{6, 28, 50}},
	{11, 324, 20, 4, 81, 0, 0, []int{6, 30, 54}},
	{12, 370, 24, 2, 92, 2, 93, []int{6, 32, 58}},
	{13, 428, 26, 4, 107, 0, 0, []int{6, 34, 62}},
	{14, 461, 30, 3, 115, 1, 116, []int{6, 26, 46, 66}},
	{15, 523, 22, 5, 87, 1, 88, []int{6, 26, 48, 70}},
}

// Precomputed 18-bit version info bits for versions 7..15 (ISO/IEC 18004 Annex D).
var qrVersionInfo = map[int]uint32{
	7:  0x07C94,
	8:  0x085BC,
	9:  0x09A99,
	10: 0x0A4D3,
	11: 0x0BBF6,
	12: 0x0C762,
	13: 0x0D847,
	14: 0x0E60D,
	15: 0x0F928,
}

// Precomputed 15-bit format info for Level L (01) and Mask 0..7 (ISO/IEC 18004 Annex C).
var qrFormatInfoL = [8]uint16{
	0x77C4, 0x72F3, 0x7DAA, 0x789D, 0x662F, 0x6318, 0x6C41, 0x6976,
}

// EncodeQRMatrix encodes data into an N x N boolean QR code matrix (true = dark module).
func EncodeQRMatrix(data []byte) ([][]bool, error) {
	var spec *qrVersionSpec
	for i := range qrSpecsL {
		s := &qrSpecsL[i]
		overhead := 2 // 4-bit mode + 8-bit count (+ 4-bit term)
		if s.version >= 10 {
			overhead = 3 // 4-bit mode + 16-bit count
		}
		if len(data)+overhead <= s.dataBytes {
			spec = s
			break
		}
	}
	if spec == nil {
		return nil, errors.New("payload too large for terminal QR (max ~520 bytes)")
	}

	codewords := buildDataCodewords(data, *spec)
	finalBytes := interleaveWithECC(codewords, *spec)

	size := spec.version*4 + 17
	matrix := make([][]bool, size)
	isFunc := make([][]bool, size)
	for i := range matrix {
		matrix[i] = make([]bool, size)
		isFunc[i] = make([]bool, size)
	}

	placeFunctionPatterns(matrix, isFunc, *spec)
	placeDataBits(matrix, isFunc, finalBytes)

	// Select mask 0..7 minimizing penalty score.
	bestMask := 0
	bestScore := int(^uint(0) >> 1)
	var bestMatrix [][]bool
	for mask := 0; mask < 8; mask++ {
		cand := cloneMatrix(matrix)
		applyMask(cand, isFunc, mask)
		placeFormatBits(cand, qrFormatInfoL[mask])
		if spec.version >= 7 {
			placeVersionBits(cand, qrVersionInfo[spec.version])
		}
		score := penaltyScore(cand)
		if score < bestScore {
			bestScore = score
			bestMask = mask
			bestMatrix = cand
		}
	}
	_ = bestMask
	return bestMatrix, nil
}

// RenderTerminalQR renders a QR code using Unicode half-block characters (▀, ▄, █, ' ') with quiet zone.
func RenderTerminalQR(text string) (string, error) {
	m, err := EncodeQRMatrix([]byte(text))
	if err != nil {
		return "", err
	}
	const quiet = 2
	n := len(m)
	total := n + quiet*2
	dark := func(r, c int) bool {
		rr, cc := r-quiet, c-quiet
		if rr < 0 || rr >= n || cc < 0 || cc >= n {
			return false
		}
		return m[rr][cc]
	}

	var b strings.Builder
	for r := 0; r < total; r += 2 {
		for c := 0; c < total; c++ {
			top := dark(r, c)
			bot := false
			if r+1 < total {
				bot = dark(r+1, c)
			}
			// Invert for dark terminal backgrounds: light modules use full white blocks so cameras read high contrast!
			// Actually on standard dark terminals, white foreground on black bg:
			// light = █/▀/▄, dark = space!
			topLight := !top
			botLight := !bot
			switch {
			case topLight && botLight:
				b.WriteRune('█')
			case topLight && !botLight:
				b.WriteRune('▀')
			case !topLight && botLight:
				b.WriteRune('▄')
			default:
				b.WriteRune(' ')
			}
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}

func buildDataCodewords(data []byte, spec qrVersionSpec) []byte {
	var bits []byte
	pushBits := func(val uint32, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, byte((val>>i)&1))
		}
	}

	// Mode indicator: Byte mode = 0100.
	pushBits(0b0100, 4)
	if spec.version >= 10 {
		pushBits(uint32(len(data)), 16)
	} else {
		pushBits(uint32(len(data)), 8)
	}
	for _, by := range data {
		pushBits(uint32(by), 8)
	}

	capacityBits := spec.dataBytes * 8
	for i := 0; i < 4 && len(bits) < capacityBits; i++ {
		bits = append(bits, 0)
	}
	for len(bits)%8 != 0 {
		bits = append(bits, 0)
	}

	out := make([]byte, 0, spec.dataBytes)
	for i := 0; i < len(bits); i += 8 {
		var by byte
		for j := 0; j < 8; j++ {
			by = (by << 1) | bits[i+j]
		}
		out = append(out, by)
	}
	pad := [2]byte{0xEC, 0x11}
	for idx := 0; len(out) < spec.dataBytes; idx++ {
		out = append(out, pad[idx%2])
	}
	return out
}

func interleaveWithECC(codewords []byte, spec qrVersionSpec) []byte {
	totalBlocks := spec.blocksG1 + spec.blocksG2
	dataBlocks := make([][]byte, 0, totalBlocks)
	eccBlocks := make([][]byte, 0, totalBlocks)

	gen := rsGeneratorPoly(spec.ecPerBlock)
	offset := 0
	for i := 0; i < spec.blocksG1; i++ {
		blk := codewords[offset : offset+spec.dataG1]
		offset += spec.dataG1
		dataBlocks = append(dataBlocks, blk)
		eccBlocks = append(eccBlocks, rsRemainder(blk, gen))
	}
	for i := 0; i < spec.blocksG2; i++ {
		blk := codewords[offset : offset+spec.dataG2]
		offset += spec.dataG2
		dataBlocks = append(dataBlocks, blk)
		eccBlocks = append(eccBlocks, rsRemainder(blk, gen))
	}

	maxDataLen := spec.dataG1
	if spec.dataG2 > maxDataLen {
		maxDataLen = spec.dataG2
	}
	var res []byte
	for i := 0; i < maxDataLen; i++ {
		for _, blk := range dataBlocks {
			if i < len(blk) {
				res = append(res, blk[i])
			}
		}
	}
	for i := 0; i < spec.ecPerBlock; i++ {
		for _, blk := range eccBlocks {
			res = append(res, blk[i])
		}
	}
	return res
}

func gfMul(x, y byte) byte {
	var z byte
	for i := 7; i >= 0; i-- {
		if (z & 0x80) != 0 {
			z = (z << 1) ^ 0x1D
		} else {
			z <<= 1
		}
		if ((y >> i) & 1) != 0 {
			z ^= x
		}
	}
	return z
}

func rsGeneratorPoly(degree int) []byte {
	gen := make([]byte, degree)
	gen[degree-1] = 1
	root := byte(1)
	for i := 0; i < degree; i++ {
		for j := 0; j < degree; j++ {
			gen[j] = gfMul(gen[j], root)
			if j+1 < degree {
				gen[j] ^= gen[j+1]
			}
		}
		root = gfMul(root, 0x02)
	}
	return gen
}

func rsRemainder(data, gen []byte) []byte {
	rem := make([]byte, len(gen))
	for _, b := range data {
		factor := b ^ rem[0]
		copy(rem, rem[1:])
		rem[len(rem)-1] = 0
		for i := range gen {
			rem[i] ^= gfMul(gen[i], factor)
		}
	}
	return rem
}

func placeFunctionPatterns(m, isFunc [][]bool, spec qrVersionSpec) {
	n := len(m)
	set := func(r, c int, dark bool) {
		if r >= 0 && r < n && c >= 0 && c < n {
			m[r][c] = dark
			isFunc[r][c] = true
		}
	}

	// Timing patterns.
	for i := 0; i < n; i++ {
		set(6, i, i%2 == 0)
		set(i, 6, i%2 == 0)
	}

	// Finder patterns + separators.
	finder := func(r0, c0 int) {
		for dr := -1; dr <= 7; dr++ {
			for dc := -1; dc <= 7; dc++ {
				r, c := r0+dr, c0+dc
				if r < 0 || r >= n || c < 0 || c >= n {
					continue
				}
				dark := false
				if dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6 {
					if dr == 0 || dr == 6 || dc == 0 || dc == 6 || (dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4) {
						dark = true
					}
				}
				set(r, c, dark)
			}
		}
	}
	finder(0, 0)
	finder(0, n-7)
	finder(n-7, 0)

	// Alignment patterns.
	for _, ar := range spec.align {
		for _, ac := range spec.align {
			if (ar == 6 && ac == 6) || (ar == 6 && ac == n-7) || (ar == n-7 && ac == 6) {
				continue
			}
			for dr := -2; dr <= 2; dr++ {
				for dc := -2; dc <= 2; dc++ {
					dist := maxInt(absInt(dr), absInt(dc))
					set(ar+dr, ac+dc, dist != 1)
				}
			}
		}
	}

	// Reserve format info + dark module.
	for i := 0; i <= 8; i++ {
		if i != 6 {
			set(8, i, false)
			set(i, 8, false)
		}
	}
	for i := 0; i < 8; i++ {
		set(8, n-1-i, false)
	}
	for i := 0; i < 7; i++ {
		set(n-1-i, 8, false)
	}
	set(n-8, 8, true) // Dark module

	// Reserve version info areas for version >= 7.
	if spec.version >= 7 {
		for i := 0; i < 6; i++ {
			for j := 0; j < 3; j++ {
				set(i, n-11+j, false)
				set(n-11+j, i, false)
			}
		}
	}
}

func placeDataBits(m, isFunc [][]bool, data []byte) {
	n := len(m)
	bitIdx := 0
	totalBits := len(data) * 8
	upward := true
	for col := n - 1; col >= 1; col -= 2 {
		if col == 6 {
			col--
		}
		for step := 0; step < n; step++ {
			row := step
			if upward {
				row = n - 1 - step
			}
			for dx := 0; dx < 2; dx++ {
				c := col - dx
				if isFunc[row][c] {
					continue
				}
				var dark bool
				if bitIdx < totalBits {
					dark = ((data[bitIdx>>3] >> (7 - uint(bitIdx&7))) & 1) != 0
					bitIdx++
				}
				m[row][c] = dark
			}
		}
		upward = !upward
	}
}

func applyMask(m, isFunc [][]bool, mask int) {
	n := len(m)
	for r := 0; r < n; r++ {
		for c := 0; c < n; c++ {
			if isFunc[r][c] {
				continue
			}
			var invert bool
			switch mask {
			case 0:
				invert = (r+c)%2 == 0
			case 1:
				invert = r%2 == 0
			case 2:
				invert = c%3 == 0
			case 3:
				invert = (r+c)%3 == 0
			case 4:
				invert = (r/2+c/3)%2 == 0
			case 5:
				invert = (r*c)%2+(r*c)%3 == 0
			case 6:
				invert = ((r*c)%2+(r*c)%3)%2 == 0
			case 7:
				invert = ((r+c)%2+(r*c)%3)%2 == 0
			}
			if invert {
				m[r][c] = !m[r][c]
			}
		}
	}
}

func placeFormatBits(m [][]bool, bits uint16) {
	n := len(m)
	bit := func(i int) bool { return ((bits >> i) & 1) != 0 }
	for i := 0; i <= 5; i++ {
		m[8][i] = bit(14 - i)
	}
	m[8][7] = bit(8)
	m[8][8] = bit(7)
	m[7][8] = bit(6)
	for i := 0; i <= 5; i++ {
		m[5-i][8] = bit(5 - i)
	}
	for i := 0; i <= 6; i++ {
		m[n-1-i][8] = bit(14 - i)
	}
	for i := 0; i <= 7; i++ {
		m[8][n-8+i] = bit(7 - i)
	}
}

func placeVersionBits(m [][]bool, bits uint32) {
	n := len(m)
	for i := 0; i < 18; i++ {
		dark := ((bits >> i) & 1) != 0
		r := i / 3
		c := n - 11 + (i % 3)
		m[r][c] = dark
		m[c][r] = dark
	}
}

func penaltyScore(m [][]bool) int {
	n := len(m)
	score := 0
	// Rule 1: adjacent same-color runs >= 5.
	for r := 0; r < n; r++ {
		run := 1
		for c := 1; c < n; c++ {
			if m[r][c] == m[r][c-1] {
				run++
			} else {
				if run >= 5 {
					score += run - 2
				}
				run = 1
			}
		}
		if run >= 5 {
			score += run - 2
		}
	}
	for c := 0; c < n; c++ {
		run := 1
		for r := 1; r < n; r++ {
			if m[r][c] == m[r-1][c] {
				run++
			} else {
				if run >= 5 {
					score += run - 2
				}
				run = 1
			}
		}
		if run >= 5 {
			score += run - 2
		}
	}
	// Rule 2: 2x2 same-color blocks.
	for r := 0; r < n-1; r++ {
		for c := 0; c < n-1; c++ {
			v := m[r][c]
			if m[r][c+1] == v && m[r+1][c] == v && m[r+1][c+1] == v {
				score += 3
			}
		}
	}
	return score
}

func cloneMatrix(src [][]bool) [][]bool {
	out := make([][]bool, len(src))
	for i := range src {
		out[i] = make([]bool, len(src[i]))
		copy(out[i], src[i])
	}
	return out
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
