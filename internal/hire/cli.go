package hire

import (
	"errors"
	"flag"
	"io"
	"strings"
)

type CLIOptions struct {
	Agent, Model, Effort, Role, Directory, Title, Task, Bin string
	List, Help                                              bool
}

func ParseCLIArgs(args []string, stdin io.Reader) (CLIOptions, error) {
	var out CLIOptions
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			out.Help = true
			return out, nil
		}
	}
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
	if len(parts) == 0 {
		return out, errors.New("task is required")
	}
	return out, nil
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
		"      --bin PATH                Agent executable for this hire (overrides AGENT_OFFICE_<AGENT>_BIN)\n" +
		"      --list                    Print available agents, models, efforts, and roles as JSON\n" +
		"  -h, --help                    Show this help\n\n" +
		"List hired panes with: agent-office hired. Copy the full paneId for wait, answer, and dismiss.\n\n" +
		"The developer role starts Gemini with auto_edit and Claude with acceptEdits; shell commands still ask.\n\n" +
		"Task may be passed as arguments after the options, or use '-' to read it from stdin.\n\n" +
		"Output: one JSON line on stdout. Success returns {\"status\":\"started\",\"paneId\":\"...\",\"worklaneId\":\"...\"} and exit code 0.\n" +
		"Use the full paneId from agent-office hired with wait, answer, or dismiss.\n" +
		"Errors return {\"status\":\"error\",\"reason\":\"...\"} and exit code 1; a rejected request uses status \"rejected\" and exit code 3.\n"
}
