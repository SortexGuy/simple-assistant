package sources

import (
	"context"
	"errors"
	"testing"
)

func TestOnlyWhatsAppSourcesCanSend(t *testing.T) {
	for _, k := range []Kind{KindGmail, KindTelegram, KindGitHub, KindJira, KindBitbucket, KindSlack, KindDiscord} {
		if CanSend(k) {
			t.Errorf("%s must stay read-only", k)
		}
	}
	if !CanSend(KindWhatsApp) {
		t.Fatal("WhatsApp answers the owner's # commands")
	}
}

func TestWhatsAppAnswersCommandsUnlessTheOwnerOptsOut(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	phone, err := s.Create(ctx, New{Name: "Phone", Kind: KindWhatsApp})
	if err != nil || !phone.Commands {
		t.Fatalf("on by default: %+v %v", phone, err)
	}
	if on, err := s.AnswersCommands(ctx, phone.ID); err != nil || !on {
		t.Fatalf("answers: %v %v", on, err)
	}
	quiet, err := s.Create(ctx, New{Name: "Work phone", Kind: KindWhatsApp, Commands: ptr(false)})
	if err != nil || quiet.Commands {
		t.Fatalf("opted out at setup: %+v %v", quiet, err)
	}
	if on, _ := s.AnswersCommands(ctx, quiet.ID); on {
		t.Fatal("an opted-out source must not answer")
	}
	phone, err = s.Update(ctx, phone.ID, Patch{Commands: ptr(false)})
	if err != nil || phone.Commands {
		t.Fatalf("opted out later: %+v %v", phone, err)
	}
	if phone, _ = s.Update(ctx, phone.ID, Patch{Commands: ptr(true)}); !phone.Commands {
		t.Fatal("opted back in")
	}
	if _, err := s.AnswersCommands(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown source: %v", err)
	}
}

func TestReadOnlySourcesCannotTurnCommandsOn(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	mail, err := s.Create(ctx, New{Name: "Mail", Kind: KindGmail})
	if err != nil || mail.Commands {
		t.Fatalf("gmail: %+v %v", mail, err)
	}
	if _, err := s.Create(ctx, New{Name: "Mail", Kind: KindGmail, Commands: ptr(true)}); !errors.Is(err, ErrCannotSend) {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.Update(ctx, mail.ID, Patch{Commands: ptr(true)}); !errors.Is(err, ErrCannotSend) {
		t.Fatalf("update: %v", err)
	}
	if _, err := s.Create(ctx, New{Name: "TG", Kind: KindTelegram, Commands: ptr(false)}); err != nil {
		t.Fatalf("off is always fine: %v", err)
	}
}
