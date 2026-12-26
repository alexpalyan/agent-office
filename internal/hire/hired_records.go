package hire

import (
	"errors"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alexpalyan/agent-office/internal/state"
	"github.com/alexpalyan/agent-office/internal/stateclient"
	"github.com/alexpalyan/agent-office/internal/statedb"
	"github.com/alexpalyan/agent-office/internal/transcript"
)

const hiredRecordTTL = 7 * 24 * time.Hour

var bootTimeSecondsPattern = regexp.MustCompile(`\bsec\s*=\s*(\d+)`)
var systemBootTime = readSystemBootTime
var processStartTimeMs = state.ProcessStartTimeMs

type hiredPaneRecord struct {
	LaunchID          string    `json:"launchId,omitempty"`
	Agent             string    `json:"agent"`
	WorklaneID        string    `json:"worklaneId"`
	PID               int       `json:"pid"`
	AgentPID          int       `json:"agentPid"`
	BootTime          time.Time `json:"bootTime"`
	CreatedAt         time.Time `json:"createdAt"`
	TranscriptPath    string    `json:"transcriptPath"`
	LastAnswerAt      time.Time `json:"lastAnswerAt,omitempty"`
	Dismissing        bool      `json:"dismissing,omitempty"`
	SessionID         string    `json:"sessionId,omitempty"`
	EndedAt           time.Time `json:"endedAt,omitempty"`
	ResumeFailed      bool      `json:"resumeFailed,omitempty"`
	OfficeState       string    `json:"-"`
	OfficeStatus      string    `json:"-"`
	OfficePromptAt    int64     `json:"-"`
	OfficeInterruptAt int64     `json:"-"`
}

func hiredStateClient(homeDir string) (*stateclient.Client, error) {
	return stateclient.New(homeDir, 0)
}

func hiredToState(paneID string, r hiredPaneRecord) statedb.Hired {
	h := statedb.Hired{PaneID: paneID, LaunchID: r.LaunchID, Agent: r.Agent, WorklaneID: r.WorklaneID, PID: r.PID, AgentPID: r.AgentPID, BootTime: r.BootTime.Unix(), CreatedAt: r.CreatedAt.UTC().UnixMilli(), TranscriptPath: r.TranscriptPath, SessionID: r.SessionID, ResumeFailed: r.ResumeFailed}
	if !r.EndedAt.IsZero() {
		v := r.EndedAt.UTC().UnixMilli()
		h.EndedAt = &v
	}
	if !r.LastAnswerAt.IsZero() {
		v := r.LastAnswerAt.UTC().UnixMilli()
		h.LastAnswerAt = &v
	}
	if r.Dismissing {
		v := time.Now().UTC().UnixMilli()
		h.DismissingAt = &v
	}
	return h
}

func hiredFromState(h *statedb.Hired) hiredPaneRecord {
	r := hiredPaneRecord{LaunchID: h.LaunchID, Agent: h.Agent, WorklaneID: h.WorklaneID, PID: h.PID, AgentPID: h.AgentPID, BootTime: time.Unix(h.BootTime, 0).UTC(), CreatedAt: time.UnixMilli(h.CreatedAt).UTC(), TranscriptPath: h.TranscriptPath, Dismissing: h.DismissingAt != nil, SessionID: h.SessionID, ResumeFailed: h.ResumeFailed}
	if h.EndedAt != nil {
		r.EndedAt = time.UnixMilli(*h.EndedAt).UTC()
	}
	if h.LastAnswerAt != nil {
		r.LastAnswerAt = time.UnixMilli(*h.LastAnswerAt).UTC()
	}
	return r
}

func putHiredRecord(homeDir, paneID string, record hiredPaneRecord) error {
	if !paneIDRE.MatchString(paneID) || !worklaneRE.MatchString(record.WorklaneID) || record.PID <= 1 || record.AgentPID <= 1 || record.BootTime.IsZero() || record.CreatedAt.IsZero() {
		return errors.New("invalid hired pane record")
	}
	if _, ok := findSpec(record.Agent); !ok {
		return errors.New("invalid hired pane agent")
	}
	c, err := hiredStateClient(homeDir)
	if err != nil {
		return err
	}
	return c.PutHired(hiredToState(paneID, record))
}

func deleteHiredRecord(homeDir, paneID string) error {
	if !paneIDRE.MatchString(paneID) {
		return errors.New("invalid pane id")
	}
	c, err := hiredStateClient(homeDir)
	if err != nil {
		return err
	}
	reason := "wrapper-exited"
	if hiredPaneMarkedDismissing(homeDir, paneID) {
		reason = "dismiss"
	}
	return closeHiredRecord(homeDir, paneID, "wrapper", "agent", reason, c)
}

func closeHiredRecord(homeDir, paneID, proc, op, reason string, clients ...*stateclient.Client) error {
	var client *stateclient.Client
	if len(clients) > 0 {
		client = clients[0]
	} else {
		var err error
		client, err = hiredStateClient(homeDir)
		if err != nil {
			return err
		}
	}
	err := client.DeleteHired(paneID)
	result := "hired-closed"
	if err != nil {
		result = "hired-close-failed"
	}
	writeControlLog(homeDir, controlLogEntry{Proc: proc, Op: op, Pane: paneID, Result: result, Reason: reason})
	return err
}

func setHiredPaneDismissing(homeDir, cli, socket, paneID, worklaneID string, expectedAgentPID int, dismissing bool, callers ...string) (hiredPaneRecord, bool) {
	proc, op := callerFields(callers)
	record, ok := readValidHiredRecordBy(homeDir, cli, socket, paneID, worklaneID, proc, op)
	if !ok || (expectedAgentPID > 1 && record.AgentPID != expectedAgentPID) {
		return hiredPaneRecord{}, false
	}
	var at *int64
	if dismissing {
		value := time.Now().UTC().UnixMilli()
		at = &value
	}
	patch := statedb.HiredPatch{DismissingAt: at, ClearDismissingAt: !dismissing}
	client, err := hiredStateClient(homeDir)
	if err != nil || client.PatchHired(paneID, record.AgentPID, patch) != nil {
		return hiredPaneRecord{}, false
	}
	record.Dismissing = dismissing
	return record, true
}

func setHiredPaneLastAnswer(homeDir, cli, socket, paneID, worklaneID string, expectedAgentPID int, at time.Time, callers ...string) bool {
	proc, op := callerFields(callers)
	record, ok := readValidHiredRecordBy(homeDir, cli, socket, paneID, worklaneID, proc, op)
	if !ok || record.AgentPID != expectedAgentPID {
		return false
	}
	client, err := hiredStateClient(homeDir)
	if err != nil {
		return false
	}
	patch := statedb.HiredPatch{}
	if at.IsZero() {
		patch.ClearLastAnswerAt = true
	} else {
		value := at.UTC().UnixMilli()
		patch.LastAnswerAt = &value
	}
	return client.PatchHired(paneID, expectedAgentPID, patch) == nil
}

func hiredPaneMarkedDismissing(homeDir, paneID string) bool {
	if homeDir == "" || !paneIDRE.MatchString(paneID) {
		return false
	}
	client, err := hiredStateClient(homeDir)
	if err != nil {
		return false
	}
	record, err := client.GetHired(paneID)
	if err != nil {
		return false
	}
	return record.DismissingAt != nil
}

// UpdateHiredTranscriptPath stores a validated Gemini session path only in an
// existing private hired-pane record. It performs no network or Zentty calls.
func UpdateHiredTranscriptPath(homeDir, paneID, path string) bool {
	userHome, err := os.UserHomeDir()
	if err != nil || homeDir == "" || !paneIDRE.MatchString(paneID) || !transcript.IsGeminiSessionPath(path, userHome) {
		return false
	}
	client, err := hiredStateClient(homeDir)
	if err != nil {
		return false
	}
	hired, err := client.GetHired(paneID)
	if err != nil || hired.Agent != "gemini" {
		return false
	}
	if hired.TranscriptPath == path {
		return true
	}
	return client.PatchHired(paneID, hired.AgentPID, statedb.HiredPatch{TranscriptPath: &path}) == nil
}

// CleanupHiredRecords removes records that can be proven stale. A record is
// returned as usable only after the current boot and process checks pass.
func CleanupHiredRecords(homeDir, cli, socket string) error {
	return cleanupHiredRecords(homeDir, cli, socket, "cli", "cleanup")
}

func cleanupHiredRecords(homeDir, cli, socket, proc, op string) error {
	_, err := loadValidHiredRecords(homeDir, cli, socket, time.Now().UTC(), proc, op)
	return err
}

func loadValidHiredRecords(homeDir, cli, socket string, now time.Time, callers ...string) (map[string]hiredPaneRecord, error) {
	proc, op := callerFields(callers)
	valid := make(map[string]hiredPaneRecord)
	if homeDir == "" {
		return valid, nil
	}
	client, err := hiredStateClient(homeDir)
	if err != nil {
		return valid, err
	}
	records, err := client.ListHired("")
	if err != nil {
		return valid, err
	}
	bootTime, bootErr := systemBootTime()
	for _, stored := range records {
		paneID := stored.PaneID
		record := hiredFromState(&stored)
		if !paneIDRE.MatchString(paneID) || !validHiredRecordFields(paneID, record, now) {
			reason := "invalid"
			if !record.CreatedAt.IsZero() && (now.Before(record.CreatedAt) || now.Sub(record.CreatedAt) > hiredRecordTTL) {
				reason = "ttl"
			}
			_ = closeHiredRecord(homeDir, paneID, proc, op, reason, client)
			continue
		}
		if !hiredWrapperIsAlive(record) {
			_ = closeHiredRecord(homeDir, paneID, proc, op, "wrapper-dead", client)
			continue
		}
		if bootErr != nil {
			continue
		}
		if record.BootTime.Unix() != bootTime.Unix() {
			_ = closeHiredRecord(homeDir, paneID, proc, op, "boot-changed", client)
			continue
		}
		valid[paneID] = record
	}
	return valid, nil
}

func callerFields(callers []string) (proc, op string) {
	proc, op = "cli", "cleanup"
	if len(callers) > 0 && callers[0] != "" {
		proc = callers[0]
	}
	if len(callers) > 1 && callers[1] != "" {
		op = callers[1]
	}
	return proc, op
}

func hiredWrapperIsAlive(record hiredPaneRecord) bool {
	if !processIsAlive(record.PID) {
		return false
	}
	if record.CreatedAt.IsZero() {
		return true
	}
	started, known := processStartTimeMs(record.PID)
	return wrapperStartTimeMatches(record.CreatedAt, started, known)
}

func wrapperStartTimeMatches(createdAt time.Time, startedAtMs int64, known bool) bool {
	return !known || startedAtMs <= createdAt.UnixMilli()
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
	return readValidHiredRecordBy(homeDir, cli, socket, paneID, worklaneID, "cli", "read-hired")
}

func readValidHiredRecordBy(homeDir, cli, socket, paneID, worklaneID, proc, op string) (hiredPaneRecord, bool) {
	if homeDir == "" || !paneIDRE.MatchString(paneID) || !worklaneRE.MatchString(worklaneID) {
		return hiredPaneRecord{}, false
	}
	client, err := hiredStateClient(homeDir)
	if err != nil {
		return hiredPaneRecord{}, false
	}
	stored, err := client.GetHired(paneID)
	if err != nil {
		return hiredPaneRecord{}, false
	}
	record := hiredFromState(stored)
	if record.Agent == "claude" {
		if runtime, runtimeErr := client.GetHiredRuntime(paneID); runtimeErr == nil && runtime.Session != nil {
			record.OfficeState = runtime.Session.State
			record.OfficeStatus = runtime.Session.LastStatus
			record.OfficePromptAt = runtime.Session.LastPromptAt
			record.OfficeInterruptAt = runtime.Session.LastInterruptedAt
		}
	}
	if record.WorklaneID != worklaneID {
		return hiredPaneRecord{}, false
	}
	bootTime, err := systemBootTime()
	if err != nil {
		return hiredPaneRecord{}, false
	}
	if !validHiredRecordMetadata(paneID, record, time.Now().UTC(), bootTime, true) || !hiredWrapperIsAlive(record) {
		reason := "invalid"
		if !hiredWrapperIsAlive(record) {
			reason = "wrapper-dead"
		} else if record.BootTime.Unix() != bootTime.Unix() {
			reason = "boot-changed"
		} else if !nowWithinTTL(record, time.Now().UTC()) {
			reason = "ttl"
		}
		_ = closeHiredRecord(homeDir, paneID, proc, op, reason, client)
		return hiredPaneRecord{}, false
	}
	return record, true
}

func nowWithinTTL(record hiredPaneRecord, now time.Time) bool {
	return !record.CreatedAt.IsZero() && !now.Before(record.CreatedAt) && now.Sub(record.CreatedAt) <= hiredRecordTTL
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

// processConfirmedDead only returns true when the OS confirms that this PID
// does not exist. Unknown PID and permission errors are treated as live.
func processConfirmedDead(pid int) bool {
	if pid <= 1 {
		return false
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return errors.Is(process.Signal(syscall.Signal(0)), syscall.ESRCH)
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
