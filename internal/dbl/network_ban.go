package dbl

import (
	"database/sql"
	"fmt"
	"net/netip"
	"time"

	"github.com/dustin/go-humanize"

	"github.com/espebra/filebin2/internal/ds"
)

type NetworkBanDao struct {
	db      *sql.DB
	metrics DBMetricsObserver
}

// BanNetwork bans the address range. The range is stored without host bits,
// so 192.0.2.17/24 bans 192.0.2.0/24. Banning a range that is already
// banned keeps the existing ban.
func (d *NetworkBanDao) BanNetwork(network netip.Prefix, bannedBy string) (err error) {
	if !network.IsValid() {
		return fmt.Errorf("invalid network")
	}
	sqlStatement := "INSERT INTO network_ban (network, banned_at, banned_by) VALUES ($1, $2, $3) ON CONFLICT (network) DO NOTHING"
	t0 := time.Now()
	_, err = d.db.Exec(sqlStatement, network.Masked().String(), time.Now().UTC(), bannedBy)
	observeQuery(d.metrics, "network_ban_network", t0, err)
	return err
}

// BanASN bans the autonomous system. Banning an autonomous system that is
// already banned keeps the existing ban.
func (d *NetworkBanDao) BanASN(asn int, bannedBy string) (err error) {
	if asn <= 0 {
		return fmt.Errorf("invalid ASN %d", asn)
	}
	sqlStatement := "INSERT INTO network_ban (asn, banned_at, banned_by) VALUES ($1, $2, $3) ON CONFLICT (asn) DO NOTHING"
	t0 := time.Now()
	_, err = d.db.Exec(sqlStatement, asn, time.Now().UTC(), bannedBy)
	observeQuery(d.metrics, "network_ban_asn", t0, err)
	return err
}

// Unban removes the ban. It reports whether the ban existed.
func (d *NetworkBanDao) Unban(id int64) (found bool, err error) {
	sqlStatement := "DELETE FROM network_ban WHERE id = $1"
	t0 := time.Now()
	res, err := d.db.Exec(sqlStatement, id)
	observeQuery(d.metrics, "network_ban_unban", t0, err)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// GetAll returns the bans, newest first.
func (d *NetworkBanDao) GetAll() (bans []ds.NetworkBan, err error) {
	sqlStatement := "SELECT id, COALESCE(network::text, ''), COALESCE(asn, 0), banned_at, banned_by FROM network_ban ORDER BY banned_at DESC, id DESC"
	t0 := time.Now()
	rows, err := d.db.Query(sqlStatement)
	observeQuery(d.metrics, "network_ban_get_all", t0, err)
	if err != nil {
		return bans, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var ban ds.NetworkBan
		if err = rows.Scan(&ban.ID, &ban.Network, &ban.ASN, &ban.BannedAt, &ban.BannedBy); err != nil {
			return bans, err
		}
		ban.BannedAt = ban.BannedAt.UTC()
		ban.BannedAtRelative = humanize.Time(ban.BannedAt)
		bans = append(bans, ban)
	}
	if err = rows.Err(); err != nil {
		return bans, err
	}
	return bans, nil
}
