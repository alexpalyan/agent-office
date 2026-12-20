package hire

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alexpalyan/agent-office/internal/transcript"
	"github.com/alexpalyan/agent-office/internal/zentty"
)

const hiredRecordTTL = 7 * 24 * time.Hour

var bootTimeSecondsPattern = regexp.MustCompile(`\bsec\s*=\s*(\d+)`)
var systemBootTime = readSystemBootTime

type hiredPaneRecord struct {
	Agent          string    `json:"agent"`
	WorklaneID     string    `json:"worklaneId"`
	PID            int       `json:"pid"`
	AgentPID       int       `json:"agentPid"`
	BootTime       time.Time `json:"bootTime"`
	CreatedAt      time.Time `json:"createdAt"`
	TranscriptPath string    `json:"transcriptPath"`
	LastAnswerAt   time.Time `json:"lastAnswerAt,omitempty"`
	Dismissing     bool      `json:"dismissing,omitempty"`
}

func hiredRecordsDir(homeDir string) string { return filepath.Join(homeDir, "hired") }

func writeHiredPaneRecord(homeDir, paneID string, record hiredPaneRecord) error {
	if !paneIDRE.MatchString(paneID) || !worklaneRE.MatchString(record.WorklaneID) || record.PID <= 1 || record.AgentPID <= 1 || record.BootTime.IsZero() || record.CreatedAt.IsZero() {
		return errors.New("invalid hired pane record")
	}
	if _, ok := findSpec(record.Agent); !ok {
		return errors.New("invalid hired pane agent")
	}
	dir := hiredRecordsDir(homeDir)
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return writePrivateAtomic(filepath.Join(dir, paneID+".json"), data)
}

func removeHiredPaneRecord(homeDir, paneID string) {
	if paneIDRE.MatchString(paneID) {
		_ = os.Remove(filepath.Join(hiredRecordsDir(homeDir), paneID+".json"))
	}
}

func setHiredPaneDismissing(homeDir, cli, socket, paneID, worklaneID string, expectedAgentPID int, dismissing bool) (hiredPaneRecord, bool) {
	record, ok := readValidHiredRecord(homeDir, cli, socket, paneID, worklaneID)
	if !ok || (expectedAgentPID > 1 && record.AgentPID != expectedAgentPID) {
		return hiredPaneRecord{}, false
	}
	record.Dismissing = dismissing
	data, err := json.Marshal(record)
	if err != nil || writePrivateAtomic(filepath.Join(hiredRecordsDir(homeDir), paneID+".json"), data) != nil {
		return hiredPaneRecord{}, false
	}
	return record, true
}

func setHiredPaneLastAnswer(homeDir, cli, socket, paneID, worklaneID string, expectedAgentPID int, at time.Time) bool {
	record, ok := readValidHiredRecord(homeDir, cli, socket, paneID, worklaneID)
	if !ok || record.AgentPID != expectedAgentPID {
		return false
	}
	record.LastAnswerAt = at.UTC().Truncate(time.Second)
	data, err := json.Marshal(record)
	return err == nil && writePrivateAtomic(filepath.Join(hiredRecordsDir(homeDir), paneID+".json"), data) == nil
}

func hiredPaneMarkedDismissing(homeDir, paneID string) bool {
	if homeDir == "" || !paneIDRE.MatchString(paneID) || rejectSymlink(homeDir) != nil || rejectSymlink(hiredRecordsDir(homeDir)) != nil {
		return false
	}
	f, err := openPrivateRegular(filepath.Join(hiredRecordsDir(homeDir), paneID+".json"))
	if err != nil {
		return false
	}
	defer f.Close()
	var record hiredPaneRecord
	return json.NewDecoder(io.LimitReader(f, 4096)).Decode(&record) == nil && record.Dismissing
}

// UpdateHiredTranscriptPath stores a validated Gemini session path only in an
// existing private hired-pane record. It performs no network or Zentty calls.
func UpdateHiredTranscriptPath(homeDir, paneID, path string) bool {
	userHome, err := os.UserHomeDir()
	if err != nil || homeDir == "" || !paneIDRE.MatchString(paneID) || !transcript.IsGeminiSessionPath(path, userHome) {
		return false
	}
	dir := hiredRecordsDir(homeDir)
	if rejectSymlink(homeDir) != nil || rejectSymlink(dir) != nil {
		return false
	}
	recordPath := filepath.Join(dir, paneID+".json")
	f, err := openPrivateRegular(recordPath)
	if err != nil {
		return false
	}
	var record hiredPaneRecord
	err = json.NewDecoder(io.LimitReader(f, 4096)).Decode(&record)
	_ = f.Close()
	if err != nil || record.Agent != "gemini" {
		return false
	}
	if record.TranscriptPath == path {
		return true
	}
	record.TranscriptPath = path
	data, err := json.Marshal(record)
	if err != nil || ensurePrivateDir(dir) != nil || writePrivateAtomic(recordPath, data) != nil {
		return false
	}
	return true
}

// CleanupHiredRecords removes records that can be proven stale. A record is
// returned as usable only after the current boot, process, and pane checks pass.
func CleanupHiredRecords(homeDir, cli, socket string) error {
	_, err := loadValidHiredRecords(homeDir, cli, socket, time.Now().UTC())
	return err
}

func loadValidHiredRecords(homeDir, cli, socket string, now time.Time) (map[string]hiredPaneRecord, error) {
	valid := make(map[string]hiredPaneRecord)
	if homeDir == "" {
		return valid, nil
	}
	if err := rejectSymlink(homeDir); err != nil {
		return valid, err
	}
	dir := hiredRecordsDir(homeDir)
	if err := rejectSymlink(dir); err != nil {
		return valid, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return valid, nil
	}
	if err != nil {
		return valid, err
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() {
		return valid, errors.New("invalid hired records directory")
	}
	if dirInfo.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return valid, err
		}
	}
	bootTime, bootErr := systemBootTime()
	paneCache := make(map[string]map[string]bool)
	checkedWorklanes := make(map[string]bool)
	for _, entry := range entries {
		name := entry.Name()
		paneID := strings.TrimSuffix(name, ".json")
		if filepath.Ext(name) != ".json" || !paneIDRE.MatchString(paneID) || entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, name)
		if entry.Type()&os.ModeSymlink != 0 {
			_ = os.Remove(path)
			continue
		}
		f, openErr := openPrivateRegular(path)
		if openErr != nil {
			_ = os.Remove(path)
			continue
		}
		var record hiredPaneRecord
		decodeErr := json.NewDecoder(io.LimitReader(f, 4096)).Decode(&record)
		_ = f.Close()
		if decodeErr != nil || !validHiredRecordFields(paneID, record, now) {
			_ = os.Remove(path)
			continue
		}
		if !processIsAlive(record.PID) {
			_ = os.Remove(path)
			continue
		}
		if bootErr != nil {
			continue
		}
		if record.BootTime.Unix() != bootTime.Unix() {
			_ = os.Remove(path)
			continue
		}
		if !checkedWorklanes[record.WorklaneID] {
			checkedWorklanes[record.WorklaneID] = true
			if cli != "" {
				paneCache[record.WorklaneID], _ = listWorklanePaneIDs(context.Background(), cli, socket, record.WorklaneID)
			}
		}
		panes, listed := paneCache[record.WorklaneID]
		if !listed {
			// Zentty could not confirm presence, so the record is unusable. Keep it
			// until a successful listing can prove it stale.
			continue
		}
		if !panes[paneID] {
			_ = os.Remove(path)
			continue
		}
		valid[paneID] = record
	}
	return valid, nil
}

func validHiredRecordMetadata(paneID string, record hiredPaneRecord, now, bootTime time.Time, haveBootTime bool) bool {
	if !validHiredRecordFields(paneID, record, now) || record.BootTime.IsZero() {
		return false
	}
	return haveBootTime && record.BootTime.Unix() == bootTime.Unix()
}

func validHiredRecordFields(paneID string, record hiredPaneRecord, now time.Time) bool {
	if !paneIDRE.MatchString(paneID) || !worklaneRE.MatchString(record.WorklaneID) || record.PID <= 1 || record.CreatedAt.IsZero() || record.BootTime.IsZero() {
		return false
	}
	if _, ok := findSpec(record.Agent); !ok {
		return false
	}
	return !now.Before(record.CreatedAt) && now.Sub(record.CreatedAt) <= hiredRecordTTL
}

func readValidHiredRecord(homeDir, cli, socket, paneID, worklaneID string) (hiredPaneRecord, bool) {
	if homeDir == "" || !paneIDRE.MatchString(paneID) || !worklaneRE.MatchString(worklaneID) {
		return hiredPaneRecord{}, false
	}
	if rejectSymlink(homeDir) != nil {
		return hiredPaneRecord{}, false
	}
	dir := hiredRecordsDir(homeDir)
	if rejectSymlink(dir) != nil {
		return hiredPaneRecord{}, false
	}
	f, err := openPrivateRegular(filepath.Join(dir, paneID+".json"))
	if err != nil {
		return hiredPaneRecord{}, false
	}
	var record hiredPaneRecord
	err = json.NewDecoder(io.LimitReader(f, 4096)).Decode(&record)
	_ = f.Close()
	if err != nil || record.WorklaneID != worklaneID {
		return hiredPaneRecord{}, false
	}
	bootTime, err := systemBootTime()
	if err != nil {
		return hiredPaneRecord{}, false
	}
	if !validHiredRecordMetadata(paneID, record, time.Now().UTC(), bootTime, true) || !processIsAlive(record.PID) {
		removeHiredPaneRecord(homeDir, paneID)
		return hiredPaneRecord{}, false
	}
	panes, err := listWorklanePaneIDs(context.Background(), cli, socket, worklaneID)
	if err != nil {
		return hiredPaneRecord{}, false
	}
	if !panes[paneID] {
		removeHiredPaneRecord(homeDir, paneID)
		return hiredPaneRecord{}, false
	}
	return record, true
}

func listWorklanePaneIDs(parent context.Context, cli, socket, worklaneID string) (map[string]bool, error) {
	if cli == "" || !worklaneRE.MatchString(worklaneID) {
		return nil, errors.New("invalid Zentty listing request")
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "list", "--json", "--worklane-id", worklaneID, "panes")
	cmd.Env = zentty.CommandEnv(socket)
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID       string `json:"id"`
		Worklane string `json:"worklaneID"`
	}
	if err := json.Unmarshal(output, &rows); err != nil {
		return nil, err
	}
	panes := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.ID != "" && row.Worklane == worklaneID {
			panes[row.ID] = true
		}
	}
	return panes, nil
}

func processIsAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, os.ErrPermission)
}

func readSystemBootTime() (time.Time, error) {
	var raw []byte
	var err error
	switch runtime.GOOS {
	case "darwin":
		tool := "/usr/sbin/sysctl"
		if _, statErr := os.Stat(tool); statErr != nil {
			tool, err = exec.LookPath("sysctl")
			if err != nil {
				return time.Time{}, err
			}
		}
		raw, err = exec.Command(tool, "-n", "kern.boottime").Output()
	case "linux":
		raw, err = os.ReadFile("/proc/stat")
	default:
		return time.Time{}, errors.New("unsupported system boot time source")
	}
	if err != nil {
		return time.Time{}, err
	}
	if runtime.GOOS == "linux" {
		for _, line := range strings.Split(string(raw), "\n") {
			if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "btime" {
				raw = []byte(fields[1])
				break
			}
		}
	} else {
		matches := bootTimeSecondsPattern.FindSubmatch(raw)
		if len(matches) != 2 {
			return time.Time{}, errors.New("could not parse system boot time")
		}
		raw = matches[1]
	}
	seconds, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || seconds <= 0 {
		return time.Time{}, errors.New("could not parse system boot time")
	}
	return time.Unix(seconds, 0).UTC(), nil
}
