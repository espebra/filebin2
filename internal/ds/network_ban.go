package ds

import (
	"fmt"
	"time"
)

// NetworkBan rejects requests from every client in an address range or an
// autonomous system. Exactly one of Network and ASN is set.
type NetworkBan struct {
	ID               int64     `json:"id"`
	Network          string    `json:"network,omitempty"`
	ASN              int       `json:"asn,omitempty"`
	BannedAt         time.Time `json:"banned_at"`
	BannedAtRelative string    `json:"banned_at_relative"`
	BannedBy         string    `json:"banned_by"`
}

// Target returns the banned address range or autonomous system.
func (b NetworkBan) Target() string {
	if b.Network != "" {
		return b.Network
	}
	return fmt.Sprintf("AS%d", b.ASN)
}
