package hire

import (
	"errors"
	"flag"
	"io"
	"regexp"
	"strings"
)

type CLIOptions struct {
	Agent, Model, Effort, Role, Directory, Title, Task, Bin string
	ResumeSession                                           string
	Resume, AgentExplicit, List, Help                       bool
}

var cliResumeIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)
var cliUUIDResumeIDRE = regexp.MustCompile(`^[A-Fa-f0-9]{8}-[A-Fa-f0-9]{4}-[A-Fa-f0-9]{4}-[A-Fa-f0-9]{4}-[A-Fa-f0-9]{12}$`)

func ParseCLIArgs(args []string, stdin io.Reader) (CLIOptions, error) {
	var out CLIOptions
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			out.Help = true
			return out, nil
		}
	}
	args, resume, resumeSession, err := extractResumeArgs(args)
	if err != nil {
		return out, err
	}
	out.Resume, out.ResumeSession = resume, resumeSession
	out.AgentExplicit = hasAgentFlag(args)
	fs := flag.NewFlagSet("hire", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&out.Agent, "a", "claude", "")
	fs.StringVar(&out.Agent, "agent", "claude", "")
	fs.StringVar(&out.Model, "m", "default", "")
	fs.StringVar(&out.Model, "model", "default", "")
	fs.StringVar(&out.Effort, "e", "default", "")
	fs.StringVar(&out.Effort, "effort", "default", "")
	fs.StringVar(&out.Role, "r", "", "")
	fs.StringVar(&out.Role, "role", "", "")
	fs.StringVar(&out.Directory, "d", "", "")
	fs.StringVar(&out.Directory, "working-directory", "", "")
	fs.StringVar(&out.Title, "t", "", "")
	fs.StringVar(&out.Title, "title", "", "")
	fs.StringVar(&out.Bin, "bin", "", "")
	fs.BoolVar(&out.List, "list", false, "")
	if err := fs.Parse(args); err != nil {
		return out, err
	}
	if out.List {
		if fs.NArg() != 0 {
			return out, errors.New("--list takes no task")
		}
		return out, nil
	}
	parts := fs.Args()
	if len(parts) == 1 && parts[0] == "-" {
		b, err := io.ReadAll(io.LimitReader(stdin, 2<<20+1))
		if err != nil {
			return out, err
		}
		if len(b) > 2<<20 {
			return out, errors.New("task input too large")
		}
		out.Task = strings.TrimRight(string(b), "\r\n")
	} else {
		out.Task = strings.Join(parts, " ")
	}
	if len(parts) == 0 && !out.Resume {
		return out, errors.New("task is required")
	}
	if out.ResumeSession != "" {
		agent, nativeID, err := ParseResumeSession(out.Agent, out.AgentExplicit, out.ResumeSession)
		if err != nil {
			return out, err
		}
		out.Agent, out.ResumeSession = agent, nativeID
	}
	if out.Resume && out.Agent != "claude" && out.Agent != "codex" && out.Agent != "agy" {
		return out, errors.New("resume-unsupported")
	}
	return out, nil
}

func ParseRehireArgs(args []string) (string, error) {
	if len(args) != 1 || !paneIDRE.MatchString(args[0]) {
		return "", errors.New("bad-request")
	}
	return args[0], nil
}

func extractResumeArgs(args []string) ([]string, bool, string, error) {
	filtered := make([]string, 0, len(args))
	resume, session := false, ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--resume" || strings.HasPrefix(arg, "--resume=") {
			if resume {
				return nil, false, "", errors.New("duplicate --resume")
			}
			resume = true
			if strings.HasPrefix(arg, "--resume=") {
				session = strings.TrimPrefix(arg, "--resume=")
				if session == "" {
					return nil, false, "", errors.New("invalid-session-id")
				}
				continue
			}
			if i+1 < len(args) && resumeSessionToken(args[i+1]) {
				i++
				session = args[i]
			}
			continue
		}
		filtered = append(filtered, arg)
	}
	return filtered, resume, session, nil
}

func resumeSessionToken(value string) bool {
	if strings.HasPrefix(value, "claude:") || strings.HasPrefix(value, "codex:") || strings.HasPrefix(value, "antigravity:") {
		return true
	}
	return cliUUIDResumeIDRE.MatchString(value)
}

func hasAgentFlag(args []string) bool {
	for _, arg := range args {
		if arg == "-a" || arg == "--agent" || strings.HasPrefix(arg, "-a=") || strings.HasPrefix(arg, "--agent=") {
			return true
		}
	}
	return false
}

func CLIHelp() string {
	return "Usage: agent-office hire [options] <task>\n" +
		"       agent-office hire --list\n\n" +
		"Options:\n" +
		"  -a, --agent NAME              Agent (default: claude)\n" +
		"  -m, --model NAME              Model (default: default)\n" +
		"  -e, --effort NAME             Reasoning effort (default: default)\n" +
		"  -r, --role ID                 Built-in role (default: developer)\n" +
		"  -d, --working-directory PATH  Absolute working directory (default: current directory)\n" +
		"  -t, --title TITLE             New pane title\n" +
		"      --resume[=SESSION]        Resume the latest or named agent conversation\n" +
		"      --bin PATH                Agent executable for this hire (overrides AGENT_OFFICE_<AGENT>_BIN)\n" +
		"      --list                    Print available agents, models, efforts, and roles as JSON\n" +
		"  -h, --help                    Show this help\n\n" +
		"List hired panes with: agent-office hired. Copy the full paneId for wait, answer, and dismiss.\n\n" +
		"The developer role starts Gemini with auto_edit and Claude with acceptEdits; shell commands still ask.\n\n" +
		"Task may be passed as arguments after the options, or use '-' to read it from stdin.\n\n" +
		"Output: one JSON line on stdout. Success returns {\"status\":\"started\",\"paneId\":\"...\",\"worklaneId\":\"...\"} and exit code 0.\n" +
		"Use the full paneId from agent-office hired with wait, answer, or dismiss.\n" +
		"Errors return {\"status\":\"error\",\"reason\":\"...\"} and exit code 1; a rejected request uses status \"rejected\" and exit code 3.\n" +
		"Resuming a Codex conversation that is open elsewhere returns session-open-elsewhere without opening another pane.\n"
}
