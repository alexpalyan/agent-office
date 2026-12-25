package authdb

import (
	"errors"

	"github.com/alexpalyan/agent-office/internal/auth"
	"github.com/alexpalyan/agent-office/internal/statedb"
)

// NewClientStore binds client pairing and authentication to the server state DB.
func NewClientStore(db *statedb.DB) (*auth.ClientStore, error) {
	if db == nil {
		return nil, errors.New("client store unavailable")
	}
	return auth.NewClientStore(repository{db: db})
}

type repository struct{ db *statedb.DB }

func (r repository) GetClient(name string) (auth.ClientRecord, bool, error) {
	client, err := r.db.GetClient(name)
	if errors.Is(err, statedb.ErrNotFound) {
		return auth.ClientRecord{}, false, nil
	}
	if err != nil {
		return auth.ClientRecord{}, false, err
	}
	return auth.ClientRecord{Name: client.Name, Key: client.Key, CreatedAt: client.CreatedAt}, true, nil
}

func (r repository) ListClients() ([]auth.ClientRecord, error) {
	clients, err := r.db.ListClients()
	if err != nil {
		return nil, err
	}
	out := make([]auth.ClientRecord, 0, len(clients))
	for _, client := range clients {
		out = append(out, auth.ClientRecord{Name: client.Name, Key: client.Key, CreatedAt: client.CreatedAt})
	}
	return out, nil
}

func (r repository) PutClient(client auth.ClientRecord) error {
	return r.db.PutClient(statedb.Client{Name: client.Name, Key: client.Key, CreatedAt: client.CreatedAt})
}

func (r repository) DeleteClient(name string) error { return r.db.DeleteClient(name) }
