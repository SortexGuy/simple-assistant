package sources

import "time"

type Kind string

const (
	KindGmail    Kind = "gmail"
	KindTelegram Kind = "telegram"
	KindWhatsApp Kind = "whatsapp"
	// These sign in with a token or key the owner pastes in the app.
	KindGitHub    Kind = "github"
	KindJira      Kind = "jira"
	KindBitbucket Kind = "bitbucket"
	KindSlack     Kind = "slack"
	KindDiscord   Kind = "discord"
)

// CanSend tells whether a kind of source may write anything at all: only WhatsApp, which answers the owner's own
// "#" commands (internal/commands). Every other source is read-only. Keep apps/web/src/lib/sends.ts in step.
func CanSend(k Kind) bool { return k == KindWhatsApp }

type FilterMode string

const (
	FilterAll   FilterMode = "all"
	FilterAllow FilterMode = "allow"
	FilterBlock FilterMode = "block"
)

type Status string

const (
	StatusDisconnected Status = "disconnected"
	StatusConnected    Status = "connected"
	StatusError        Status = "error"
)

type ChatKind string

const (
	ChatPerson ChatKind = "person"
	ChatGroup  ChatKind = "group"
	// ChatChannel is a broadcast channel: only its admins post.
	ChatChannel ChatKind = "channel"
)

// Chat is a conversation a connector discovered; Selected means it is on the allow or block list.
type Chat struct {
	Ref           string     `json:"ref"`
	Name          string     `json:"name"`
	Kind          ChatKind   `json:"kind"`
	Selected      bool       `json:"selected"`
	LastMessageAt *time.Time `json:"last_message_at,omitempty"`
}

type Source struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Kind         Kind   `json:"kind"`
	Enabled      bool   `json:"enabled"`
	ProviderID   *int64 `json:"provider_id" tstype:"number | null"`
	SyncMinutes  *int   `json:"sync_minutes" tstype:"number | null"`
	Instructions string `json:"instructions"`
	// Commands says whether the source answers the owner's own "#" commands; only a kind that CanSend may.
	Commands      bool       `json:"commands"`
	FilterMode    FilterMode `json:"filter_mode"`
	SelectedChats int        `json:"selected_chats"`
	Status        Status     `json:"status"`
	LastReadAt    *time.Time `json:"last_read_at,omitempty"`
	Account       string     `json:"account"`
	LastError     string     `json:"last_error"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}
