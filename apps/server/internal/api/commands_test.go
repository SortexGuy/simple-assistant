package api

import (
	"net/http"
	"testing"

	"github.com/Gabo-div/n8n-assistant/server/internal/sources"
)

func TestTheListSaysWhetherCommandsAreAvailable(t *testing.T) {
	for _, on := range []bool{false, true} {
		h := newHarnessWith(t, func(d *Deps) { d.CommandsAvailable = on })
		h.login()
		if list := decode[SourceList](t, h.do("GET", "/api/sources", nil)); list.CommandsAvailable != on {
			t.Fatalf("available %v: %+v", on, list)
		}
	}
}

func TestTheOwnerCanOptOutOfCommands(t *testing.T) {
	h := newHarnessWith(t, func(d *Deps) { d.CommandsAvailable = true })
	h.login()
	quiet := decode[sources.Source](t, h.do("POST", "/api/sources", map[string]any{"name": "Phone", "kind": "whatsapp", "commands": false}))
	if quiet.Commands {
		t.Fatalf("opted out at setup: %+v", quiet)
	}
	phone := decode[sources.Source](t, h.do("POST", "/api/sources", map[string]any{"name": "Phone 2", "kind": "whatsapp"}))
	if !phone.Commands {
		t.Fatalf("on by default: %+v", phone)
	}
	if got := decode[sources.Source](t, h.do("PATCH", "/api/sources/"+itoa(phone.ID), map[string]any{"commands": false})); got.Commands {
		t.Fatalf("opted out later: %+v", got)
	}
	if rec := h.do("POST", "/api/sources", map[string]any{"name": "Mail", "kind": "gmail", "commands": true}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("gmail can't send: %d", rec.Code)
	}
}
