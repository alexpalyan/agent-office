package statedb

import (
	"errors"
	"time"

	"github.com/alexpalyan/agent-office/internal/zentty"
)

func PaneRecord(p Pane) zentty.PaneRecord {
	return zentty.PaneRecord{SessionID: p.SessionID, Tool: p.Tool, PaneID: p.PaneID, Token: p.Token, Socket: p.Socket, WorklaneID: p.WorklaneID, CLI: p.CLI, UpdatedAt: time.UnixMilli(p.UpdatedAt).UTC()}
}

func PaneState(p zentty.PaneRecord) Pane {
	return Pane{SessionID: p.SessionID, Tool: p.Tool, PaneID: p.PaneID, WorklaneID: p.WorklaneID, Socket: p.Socket, CLI: p.CLI, Token: p.Token, UpdatedAt: p.UpdatedAt.UnixMilli()}
}

func (d *DB) PaneSource() *zentty.PaneSource {
	return &zentty.PaneSource{
		Get: func(session string) (zentty.PaneRecord, bool, error) {
			p, err := d.GetPane("", session)
			if errors.Is(err, ErrNotFound) {
				return zentty.PaneRecord{}, false, nil
			}
			if err != nil {
				return zentty.PaneRecord{}, false, err
			}
			return PaneRecord(*p), true, nil
		},
		List: func() ([]zentty.PaneRecord, error) {
			panes, err := d.ListPanes("")
			if err != nil {
				return nil, err
			}
			out := make([]zentty.PaneRecord, 0, len(panes))
			for _, p := range panes {
				out = append(out, PaneRecord(p))
			}
			return out, nil
		},
		Put:    func(p zentty.PaneRecord) error { return d.PutPane(PaneState(p)) },
		Delete: func(session string) error { return d.DeletePane("", session) },
	}
}
