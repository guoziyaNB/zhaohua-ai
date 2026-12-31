package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	updaterStateFileName = "updater-state.json"
	badVersionsFileName  = "bad-versions.json"
	tentativeCrashLimit  = 2
)

// updaterState mirrors server/internal/updater's persistedUpdaterState JSON schema.
type updaterState struct {
	CurrentVersion   string `json:"current_version"`
	PreviousVersion  string `json:"previous_version"`
	CodexVersion     string `json:"codex_version"`
	Channel          string `json:"channel"`
	PackSerial       int64  `json:"pack_serial"`
	ProtocolVersion  int    `json:"protocol_version"`
	State            string `json:"state"`
	Tentative        bool   `json:"tentative"`
	TentativeCrashes int    `json:"tentative_crashes"`
	AvailableVersion string `json:"available_version"`
	LastError        string `json:"last_error"`
	UpdatedAt        int64  `json:"updated_at"`
}

// badVersionEntry mirrors server/internal/updater.BadVersionEntry.
type badVersionEntry struct {
	Version    string `json:"version"`
	Reason     string `json:"reason"`
	RecordedAt int64  `json:"recorded_at"`
}

type minimalNodeConfig struct {
	ListenPort  int  `json:"listen_port"`
	BehindProxy bool `json:"behind_proxy"`
}

type watchdogStatus struct {
	Mode             string       `json:"mode"` // normal | safe_mode | starting
	HomeDir          string       `json:"home_dir"`
	ChildPID         int          `json:"child_pid"`
	Ready            bool         `json:"ready"`
	ConsecutiveCrash int          `json:"consecutive_crashes"`
	TotalRestarts    int          `json:"total_restarts"`
	LastError        string       `json:"last_error,omitempty"`
	UpdaterState     updaterState `json:"updater_state"`
	StartedAt        int64        `json:"started_at"`
	LastReadyAt      int64        `json:"last_ready_at,omitempty"`
	SafeModeReason   string       `json:"safe_mode_reason,omitempty"`
}

type supervisor struct {
	homeDir             string
	readyzURL           string
	probeTimeout        time.Duration
	confirmHold         time.Duration
	restartDelay        time.Duration
	fastRestartDelay    time.Duration
	symlinkPollInterval time.Duration
	symlinkSwitchGrace  time.Duration

	mu               sync.Mutex
	cmd              *exec.Cmd
	cmdDone          chan struct{}
	manualRestart    bool
	mode             string
	ready            bool
	consecutiveCrash int
	totalRestarts    int
	lastError        string
	safeModeReason   string
	startedAt        time.Time
	lastReadyAt      time.Time
	restartCh        chan struct{}
}

func newSupervisor(homeDir, readyzOverride string, probeTimeout, confirmHold time.Duration) *supervisor {
	if probeTimeout <= 0 {
		probeTimeout = 30 * time.Second
	}
	if confirmHold <= 0 {
		confirmHold = 5 * time.Second
	}
	return &supervisor{
		homeDir:             homeDir,
		readyzURL:           readyzOverride,
		probeTimeout:        probeTimeout,
		confirmHold:         confirmHold,
		restartDelay:        2 * time.Second,
		fastRestartDelay:    200 * time.Millisecond,
		symlinkPollInterval: 2 * time.Second,
		symlinkSwitchGrace:  1200 * time.Millisecond,
		mode:                "starting",
		startedAt:           time.Now(),
		restartCh:           make(chan struct{}, 1),
	}
}

func (s *supervisor) resolveDaemonBinary() (string, error) {
	candidates := []string{
		filepath.Join(s.homeDir, "current", "bin", "mewhubd"),
		filepath.Join(s.homeDir, "current", "mewhubd"),
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("mewhubd binary not found under %s/current", s.homeDir)
}

func watchdogSafePort(listenPort int) int {
	if listenPort <= 0 {
		return 8444
	}
	if listenPort >= 65535 {
		return 65534
	}
	return listenPort + 1
}

func loadMinimalNodeConfig(homeDir string) (minimalNodeConfig, bool) {
	cfgPaths := []string{
		filepath.Join(homeDir, "data", "config.json"),
	}
	if filepath.Clean(homeDir) == "/opt/mewhub" {
		cfgPaths = append(cfgPaths, "/var/lib/mewhub/config.json")
	}
	for _, cp := range cfgPaths {
		if raw, err := os.ReadFile(cp); err == nil {
			var cfg minimalNodeConfig
			if json.Unmarshal(raw, &cfg) == nil {
				return cfg, true
			}
		}
	}
	return minimalNodeConfig{}, false
}

func resolveSafeAddr(homeDir, flagVal string, flagExplicit bool) string {
	if flagExplicit {
		return strings.TrimSpace(flagVal)
	}
	port := 8443
	if cfg, ok := loadMinimalNodeConfig(homeDir); ok && cfg.ListenPort > 0 {
		port = cfg.ListenPort
	}
	return fmt.Sprintf("127.0.0.1:%d", watchdogSafePort(port))
}

func buildChildEnv(baseEnv []string, homeDir string) []string {
	requiredPathDirs := []string{"/usr/local/node/bin", "/usr/local/go/bin", "/usr/local/bin"}
	out := make([]string, 0, len(baseEnv)+3)
	existingPath := ""
	hasPath := false

	for _, kv := range baseEnv {
		switch {
		case strings.HasPrefix(kv, "MEWHUB_HOME="):
			continue
		case strings.HasPrefix(kv, "NO_PROXY="):
			continue
		case strings.HasPrefix(kv, "PATH="):
			existingPath = strings.TrimPrefix(kv, "PATH=")
			hasPath = true
			continue
		default:
			out = append(out, kv)
		}
	}

	present := make(map[string]bool)
	for _, p := range filepath.SplitList(existingPath) {
		if p != "" {
			present[filepath.Clean(p)] = true
		}
	}
	var prefix []string
	for _, dir := range requiredPathDirs {
		if !present[dir] {
			prefix = append(prefix, dir)
			present[dir] = true
		}
	}
	finalPath := existingPath
	if len(prefix) > 0 {
		joined := strings.Join(prefix, string(os.PathListSeparator))
		if existingPath != "" {
			finalPath = joined + string(os.PathListSeparator) + existingPath
		} else {
			finalPath = joined
		}
	}
	if hasPath || finalPath != "" {
		out = append(out, "PATH="+finalPath)
	}
	out = append(out, "MEWHUB_HOME="+homeDir, "NO_PROXY=127.0.0.1,localhost,::1")
	return out
}

func (s *supervisor) resolveReadyzURL() string {
	if s.readyzURL != "" {
		return s.readyzURL
	}
	port := 8443
	scheme := "https"
	if cfg, ok := loadMinimalNodeConfig(s.homeDir); ok {
		if cfg.ListenPort > 0 {
			port = cfg.ListenPort
		}
		if cfg.BehindProxy {
			scheme = "http"
		}
	}
	return fmt.Sprintf("%s://127.0.0.1:%d/readyz", scheme, port)
}

func (s *supervisor) stateFilePath() string {
	return filepath.Join(s.homeDir, "state", updaterStateFileName)
}

func (s *supervisor) badVersionsFilePath() string {
	return filepath.Join(s.homeDir, "state", badVersionsFileName)
}

func (s *supervisor) loadUpdaterState() updaterState {
	var st updaterState
	raw, err := os.ReadFile(s.stateFilePath())
	if err != nil {
		return st
	}
	_ = json.Unmarshal(raw, &st)
	return st
}

func (s *supervisor) saveUpdaterState(st updaterState) error {
	st.UpdatedAt = time.Now().UnixMilli()
	if err := os.MkdirAll(filepath.Dir(s.stateFilePath()), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(s.stateFilePath(), raw, 0o600)
}

func (s *supervisor) appendBadVersion(version, reason string) error {
	if version == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.badVersionsFilePath()), 0o700); err != nil {
		return err
	}
	var list []badVersionEntry
	if raw, err := os.ReadFile(s.badVersionsFilePath()); err == nil {
		_ = json.Unmarshal(raw, &list)
	}
	for _, e := range list {
		if e.Version == version {
			return nil
		}
	}
	list = append(list, badVersionEntry{
		Version:    version,
		Reason:     reason,
		RecordedAt: time.Now().UnixMilli(),
	})
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(s.badVersionsFilePath(), raw, 0o600)
}

// handleTrialFailure increments tentative_crashes; at 2 failures it rolls back current->previous and writes bad-versions.json.
func (s *supervisor) handleTrialFailure(reason string) (rolledBack bool, restoredVer string, err error) {
	st := s.loadUpdaterState()
	if !st.Tentative {
		return false, "", nil
	}
	st.TentativeCrashes++
	st.LastError = reason
	if st.TentativeCrashes < tentativeCrashLimit {
		_ = s.saveUpdaterState(st)
		return false, "", nil
	}

	brokenVer := st.CurrentVersion
	_ = s.appendBadVersion(brokenVer, "tentative trial failed: "+reason)

	restored, rbErr := s.rollbackSymlink()
	if rbErr != nil {
		st.State = "rollback_failed"
		st.LastError = rbErr.Error()
		_ = s.saveUpdaterState(st)
		return false, "", rbErr
	}

	st.CurrentVersion = restored
	st.State = "rolled_back"
	st.Tentative = false
	st.TentativeCrashes = 0
	st.LastError = fmt.Sprintf("auto-rolled back from %s after %d crashes: %s", brokenVer, tentativeCrashLimit, reason)
	_ = s.saveUpdaterState(st)
	return true, restored, nil
}

func (s *supervisor) confirmTentativeIfNeeded() {
	st := s.loadUpdaterState()
	if !st.Tentative {
		return
	}
	st.Tentative = false
	st.TentativeCrashes = 0
	st.State = "confirmed"
	st.LastError = ""
	if err := s.saveUpdaterState(st); err != nil {
		log.Printf("watchdog: save confirmed state failed: %v", err)
	} else {
		log.Printf("watchdog: release %s passed readyz trial and is now CONFIRMED", st.CurrentVersion)
	}
}

func (s *supervisor) rollbackSymlink() (string, error) {
	prevLink := filepath.Join(s.homeDir, "previous")
	curLink := filepath.Join(s.homeDir, "current")
	target, err := os.Readlink(prevLink)
	if err != nil {
		return "", fmt.Errorf("previous release symlink unavailable: %w", err)
	}
	tmpLink := curLink + ".rollback.tmp"
	_ = os.Remove(tmpLink)
	if err := os.Symlink(target, tmpLink); err != nil {
		return "", fmt.Errorf("create temp rollback symlink: %w", err)
	}
	if err := os.Rename(tmpLink, curLink); err != nil {
		_ = os.Remove(tmpLink)
		return "", fmt.Errorf("atomic rename rollback symlink: %w", err)
	}
	return filepath.Base(target), nil
}

// probeReadyz performs a lightweight stdlib HTTP/1.1 or HTTPS GET /readyz check without net/http (~2MB smaller binary).
func (s *supervisor) probeReadyz(ctx context.Context) bool {
	u, err := url.Parse(s.resolveReadyzURL())
	if err != nil {
		return false
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if u.Scheme == "https" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	path := u.RequestURI()
	if path == "" {
		path = "/readyz"
	}

	dialer := &net.Dialer{Timeout: 2 * time.Second}
	var conn net.Conn
	if u.Scheme == "https" {
		conn, err = tls.DialWithDialer(dialer, "tcp", host, &tls.Config{InsecureSkipVerify: true})
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", host)
	}
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\nUser-Agent: mewhub-watchdog\r\n\r\n", path, u.Host)
	if _, err := conn.Write([]byte(req)); err != nil {
		return false
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return false
	}
	return strings.Contains(line, " 200 ")
}

func (s *supervisor) clearChildAndTakeManualRestart() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cmd = nil
	s.cmdDone = nil
	s.ready = false
	manual := s.manualRestart
	s.manualRestart = false
	return manual
}

func (s *supervisor) drainRestartSignal() {
	select {
	case <-s.restartCh:
	default:
	}
}

func (s *supervisor) run(ctx context.Context) {
	currentLink := filepath.Join(s.homeDir, "current")
	for {
		if ctx.Err() != nil {
			s.stopChild()
			return
		}

		binPath, err := s.resolveDaemonBinary()
		if err != nil {
			s.enterSafeMode(ctx, err.Error())
			continue
		}

		launchedTarget, _ := os.Readlink(currentLink)
		s.drainRestartSignal()
		s.mu.Lock()
		s.manualRestart = false
		s.mu.Unlock()

		fastDelay := s.fastRestartDelay
		if fastDelay <= 0 {
			fastDelay = 200 * time.Millisecond
		}
		symlinkSwitched := func() (string, bool) {
			if launchedTarget == "" {
				return "", false
			}
			curTarget, rerr := os.Readlink(currentLink)
			if rerr != nil || curTarget == "" || curTarget == launchedTarget {
				return "", false
			}
			return curTarget, true
		}

		cmd := exec.Command(binPath, "serve", "--home", s.homeDir)
		cmd.Env = buildChildEnv(os.Environ(), s.homeDir)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr

		if err := cmd.Start(); err != nil {
			log.Printf("watchdog: failed to start %s: %v", binPath, err)
			if curTarget, switched := symlinkSwitched(); switched {
				log.Printf("watchdog: start interrupted by current symlink switch (%s -> %s), retrying immediately", launchedTarget, curTarget)
				s.mu.Lock()
				s.consecutiveCrash = 0
				s.mu.Unlock()
				select {
				case <-ctx.Done():
					return
				case <-time.After(fastDelay):
					continue
				}
			}
			rolledBack, restored, rbErr := s.handleTrialFailure(err.Error())
			if rolledBack {
				log.Printf("watchdog: auto-rolled back to %s after start failure", restored)
				continue
			}
			if rbErr != nil {
				s.enterSafeMode(ctx, rbErr.Error())
				continue
			}
			s.recordFailure(err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.restartDelay):
				continue
			}
		}

		cmdDone := make(chan struct{})
		s.mu.Lock()
		s.cmd = cmd
		s.cmdDone = cmdDone
		s.mode = "starting"
		s.ready = false
		s.totalRestarts++
		s.mu.Unlock()

		exitCh := make(chan error, 1)
		go func() {
			waitErr := cmd.Wait()
			close(cmdDone)
			exitCh <- waitErr
		}()

		readyOK, exitErr := s.waitForReadyOrExit(ctx, exitCh)
		if ctx.Err() != nil {
			s.stopChild()
			<-exitCh
			return
		}

		if !readyOK {
			manual := s.clearChildAndTakeManualRestart()
			if curTarget, switched := symlinkSwitched(); switched || manual {
				if exitErr == nil && !manual {
					s.mu.Lock()
					s.cmd = cmd
					s.cmdDone = cmdDone
					s.mu.Unlock()
					s.stopChild()
					<-exitCh
					s.clearChildAndTakeManualRestart()
				}
				if switched {
					log.Printf("watchdog: startup interrupted by current symlink switch (%s -> %s), relaunching cleanly", launchedTarget, curTarget)
				} else {
					log.Printf("watchdog: manual restart requested during startup, relaunching cleanly")
				}
				s.mu.Lock()
				s.consecutiveCrash = 0
				s.mu.Unlock()
				select {
				case <-ctx.Done():
					return
				case <-time.After(fastDelay):
					continue
				}
			}

			reason := "failed /readyz within timeout"
			if exitErr != nil {
				reason = fmt.Sprintf("daemon exited during startup: %v", exitErr)
			} else {
				log.Printf("watchdog: %s; terminating unresponsive child", reason)
				s.mu.Lock()
				s.cmd = cmd
				s.cmdDone = cmdDone
				s.mu.Unlock()
				s.stopChild()
				<-exitCh
				s.clearChildAndTakeManualRestart()
			}

			rolledBack, restored, rbErr := s.handleTrialFailure(reason)
			if rolledBack {
				log.Printf("watchdog: TENTATIVE release auto-rolled back to %s", restored)
				s.mu.Lock()
				s.consecutiveCrash = 0
				s.lastError = reason
				s.mu.Unlock()
				continue
			}
			if rbErr != nil {
				s.enterSafeMode(ctx, rbErr.Error())
				continue
			}
			crashes := s.recordFailure(reason)
			if crashes >= 5 {
				s.enterSafeMode(ctx, "repeated startup failures: "+reason)
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.restartDelay):
				continue
			}
		}

		s.mu.Lock()
		s.mode = "normal"
		s.ready = true
		s.consecutiveCrash = 0
		s.lastReadyAt = time.Now()
		s.mu.Unlock()

		pollInterval := s.symlinkPollInterval
		if pollInterval <= 0 {
			pollInterval = 2 * time.Second
		}
		symlinkTicker := time.NewTicker(pollInterval)
		confirmTimer := time.NewTimer(s.confirmHold)
		confirmed := false

	monitorLoop:
		for {
			select {
			case <-ctx.Done():
				confirmTimer.Stop()
				symlinkTicker.Stop()
				s.stopChild()
				<-exitCh
				s.clearChildAndTakeManualRestart()
				return
			case <-confirmTimer.C:
				if !confirmed {
					confirmed = true
					s.confirmTentativeIfNeeded()
				}
			case <-symlinkTicker.C:
				if curTarget, switched := symlinkSwitched(); switched {
					confirmTimer.Stop()
					symlinkTicker.Stop()
					grace := s.symlinkSwitchGrace
					if grace <= 0 {
						grace = 1200 * time.Millisecond
					}
					log.Printf("watchdog: detected current symlink switch (%s -> %s), waiting up to %v for graceful exit", launchedTarget, curTarget, grace)
					graceTimer := time.NewTimer(grace)
					exitedEarly := false
					select {
					case err := <-exitCh:
						if !graceTimer.Stop() {
							select {
							case <-graceTimer.C:
							default:
							}
						}
						exitedEarly = true
						log.Printf("watchdog: mewhubd exited gracefully after symlink switch (%v)", err)
					case <-ctx.Done():
						graceTimer.Stop()
						s.stopChild()
						<-exitCh
						s.clearChildAndTakeManualRestart()
						return
					case <-graceTimer.C:
						log.Printf("watchdog: grace window elapsed after symlink switch, stopping mewhubd")
					}
					if !exitedEarly {
						s.stopChild()
						<-exitCh
					}
					s.clearChildAndTakeManualRestart()
					s.mu.Lock()
					s.consecutiveCrash = 0
					s.mu.Unlock()
					select {
					case <-ctx.Done():
						return
					case <-time.After(fastDelay):
						break monitorLoop
					}
				}
			case err := <-exitCh:
				confirmTimer.Stop()
				symlinkTicker.Stop()
				manual := s.clearChildAndTakeManualRestart()

				reason := "daemon exited cleanly"
				if err != nil {
					reason = fmt.Sprintf("daemon crashed: %v", err)
				}
				log.Printf("watchdog: %s", reason)

				if curTarget, switched := symlinkSwitched(); switched {
					log.Printf("watchdog: detected current symlink switch (%s -> %s) on exit, relaunching cleanly", launchedTarget, curTarget)
					s.mu.Lock()
					s.consecutiveCrash = 0
					s.mu.Unlock()
					select {
					case <-ctx.Done():
						return
					case <-time.After(fastDelay):
						break monitorLoop
					}
				}
				if manual {
					log.Printf("watchdog: manual restart completed, relaunching cleanly")
					s.mu.Lock()
					s.consecutiveCrash = 0
					s.mu.Unlock()
					select {
					case <-ctx.Done():
						return
					case <-time.After(fastDelay):
						break monitorLoop
					}
				}

				if !confirmed {
					rolledBack, restored, _ := s.handleTrialFailure(reason)
					if rolledBack {
						log.Printf("watchdog: early post-ready crash triggered auto-rollback to %s", restored)
						break monitorLoop
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(s.restartDelay):
					break monitorLoop
				}
			}
		}
	}
}

func (s *supervisor) waitForReadyOrExit(ctx context.Context, exitCh <-chan error) (bool, error) {
	deadline := time.Now().Add(s.probeTimeout)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case err := <-exitCh:
			if err == nil {
				return false, errors.New("exit status 0 during startup")
			}
			return false, err
		case <-ticker.C:
			pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			ok := s.probeReadyz(pctx)
			cancel()
			if ok {
				return true, nil
			}
			if time.Now().After(deadline) {
				return false, nil
			}
		}
	}
}

func (s *supervisor) recordFailure(reason string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cmd = nil
	s.cmdDone = nil
	s.ready = false
	s.consecutiveCrash++
	s.lastError = reason
	return s.consecutiveCrash
}

func (s *supervisor) enterSafeMode(ctx context.Context, reason string) {
	s.mu.Lock()
	s.mode = "safe_mode"
	s.ready = false
	s.safeModeReason = reason
	s.lastError = reason
	s.mu.Unlock()
	log.Printf("watchdog: ENTERING SAFE MODE (%s). Waiting for recovery action or retry...", reason)

	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-s.restartCh:
		s.mu.Lock()
		s.consecutiveCrash = 0
		s.mu.Unlock()
	case <-timer.C:
	}
}

func (s *supervisor) stopChild() {
	s.mu.Lock()
	cmd := s.cmd
	cmdDone := s.cmdDone
	s.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	if cmdDone == nil {
		return
	}
	select {
	case <-cmdDone:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		select {
		case <-cmdDone:
		case <-time.After(1 * time.Second):
		}
	}
}

func (s *supervisor) statusSnapshot() watchdogStatus {
	s.mu.Lock()
	pid := 0
	if s.cmd != nil && s.cmd.Process != nil {
		pid = s.cmd.Process.Pid
	}
	st := watchdogStatus{
		Mode:             s.mode,
		HomeDir:          s.homeDir,
		ChildPID:         pid,
		Ready:            s.ready,
		ConsecutiveCrash: s.consecutiveCrash,
		TotalRestarts:    s.totalRestarts,
		LastError:        s.lastError,
		StartedAt:        s.startedAt.Unix(),
		SafeModeReason:   s.safeModeReason,
	}
	if !s.lastReadyAt.IsZero() {
		st.LastReadyAt = s.lastReadyAt.Unix()
	}
	s.mu.Unlock()
	st.UpdaterState = s.loadUpdaterState()
	return st
}

// serveSafeModeConn handles minimal HTTP/1.1 requests (/healthz, /status, POST /restart, POST /rollback) without importing net/http.
func (s *supervisor) serveSafeModeConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	br := bufio.NewReader(conn)
	reqLine, err := br.ReadString('\n')
	if err != nil {
		return
	}
	fields := strings.Fields(reqLine)
	if len(fields) < 2 {
		return
	}
	method, path := fields[0], fields[1]
	// Drain request headers.
	for {
		line, err := br.ReadString('\n')
		if err != nil || strings.TrimSpace(line) == "" {
			break
		}
	}

	writeHTTP := func(status int, statusText string, body []byte) {
		hdr := fmt.Sprintf("HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", status, statusText, len(body))
		_, _ = conn.Write([]byte(hdr))
		_, _ = conn.Write(body)
	}

	switch {
	case method == "GET" && path == "/healthz":
		writeHTTP(200, "OK", []byte(`{"status":"ok","component":"mewhub-watchdog"}`))

	case method == "GET" && path == "/status":
		body, _ := json.Marshal(s.statusSnapshot())
		writeHTTP(200, "OK", body)

	case method == "POST" && path == "/restart":
		s.mu.Lock()
		s.manualRestart = true
		s.mu.Unlock()
		s.stopChild()
		select {
		case s.restartCh <- struct{}{}:
		default:
		}
		writeHTTP(200, "OK", []byte(`{"ok":true,"restarting":true}`))

	case method == "POST" && path == "/rollback":
		restored, err := s.rollbackSymlink()
		if err != nil {
			body, _ := json.Marshal(map[string]any{"ok": false, "error": err.Error()})
			writeHTTP(400, "Bad Request", body)
			return
		}
		st := s.loadUpdaterState()
		st.CurrentVersion = restored
		st.State = "rolled_back"
		st.Tentative = false
		st.TentativeCrashes = 0
		_ = s.saveUpdaterState(st)
		s.mu.Lock()
		s.manualRestart = true
		s.mu.Unlock()
		s.stopChild()
		select {
		case s.restartCh <- struct{}{}:
		default:
		}
		body, _ := json.Marshal(map[string]any{"ok": true, "restored_version": restored})
		writeHTTP(200, "OK", body)

	default:
		writeHTTP(404, "Not Found", []byte(`{"error":"not found"}`))
	}
}

func (s *supervisor) serveSafeMode(ctx context.Context, ln net.Listener) {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		go s.serveSafeModeConn(conn)
	}
}

func resolveDefaultHome() string {
	if env := strings.TrimSpace(os.Getenv("MEWHUB_HOME")); env != "" {
		return filepath.Clean(env)
	}
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		return "/opt/mewhub"
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "mewhub")
}

func atomicWrite(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func main() {
	homeFlag := flag.String("home", resolveDefaultHome(), "MewHub installation home directory")
	readyzFlag := flag.String("readyz-url", "", "Optional override URL for /readyz probe")
	probeTimeoutFlag := flag.Duration("probe-timeout", 30*time.Second, "Startup /readyz probe timeout")
	safeAddrFlag := flag.String("safe-addr", "127.0.0.1:8444", "Minimal safe-mode status HTTP listen address (empty to disable)")
	flag.Parse()
	safeAddrExplicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "safe-addr" {
			safeAddrExplicit = true
		}
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	sup := newSupervisor(*homeFlag, *readyzFlag, *probeTimeoutFlag, 10*time.Second)

	if addr := resolveSafeAddr(*homeFlag, *safeAddrFlag, safeAddrExplicit); addr != "" {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			log.Printf("watchdog: warning: safe-mode status listener on %s unavailable: %v", addr, err)
		} else {
			log.Printf("watchdog: recovery status endpoint listening on http://%s/status", addr)
			go sup.serveSafeMode(ctx, ln)
		}
	}

	sup.run(ctx)
}
