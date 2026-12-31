//go:build !linux && !darwin

package updater

func freeDiskBytes(_ string) (uint64, error) {
	return 1 << 40, nil
}
