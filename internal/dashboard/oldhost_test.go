package dashboard

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"testing"

	"github.com/dmdhrumilmistry/setu/internal/control"
	"github.com/dmdhrumilmistry/setu/internal/host"
)

// oldService answers the control socket as setu 0.6 does: it refuses request
// fields it does not know.
func oldService(ln net.Listener, disconnected chan<- int) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		var req struct {
			Op      string `json:"op"`
			Profile string `json:"profile,omitempty"`
			Client  int    `json:"client,omitempty"`
			On      bool   `json:"on,omitempty"`
		}
		dec := json.NewDecoder(c)
		dec.DisallowUnknownFields()
		resp := control.Response{}
		switch err := dec.Decode(&req); {
		case err != nil:
			resp.Error = "malformed request"
		case req.Op == control.OpStatus:
			resp.Shares = []host.Status{
				{Profile: "other", Clients: []host.ClientStatus{{ID: 7, Name: "alice", Personal: true}}},
				{Profile: "work", Clients: []host.ClientStatus{
					{ID: 1, Name: "alice", Personal: true}, {ID: 2, Name: "bob", Personal: true},
					{ID: 3, Name: "alice"}, {ID: 4, Name: "alice", Personal: true},
				}},
			}
		case req.Op == control.OpDisconnect:
			disconnected <- req.Client
		}
		_ = json.NewEncoder(c).Encode(resp)
		c.Close()
	}
}

// The service restarts into an update only when nobody is connected, so the
// dashboard must be able to disconnect someone from the release before.
func TestDisconnectPersonFromOldService(t *testing.T) {
	dir := t.TempDir()
	ln, err := control.Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan int, 8)
	go oldService(ln, got)
	b := &localBackend{dir: dir, logf: t.Logf}
	n, err := b.disconnectPerson(context.Background(), "profile:work", "alice")
	if err != nil || n != 2 {
		t.Fatalf("disconnected %d (%v), want 2", n, err)
	}
	if ids := []int{<-got, <-got}; !slices.Equal(ids, []int{1, 4}) {
		t.Errorf("disconnected clients %v, want 1 and 4", ids)
	}
}
