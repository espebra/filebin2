package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"github.com/espebra/filebin2/internal/ds"
)

// networkBans is an in-memory copy of the network bans, so that requests
// are checked against them without a database query. It is reloaded when
// a ban changes and on an interval, which picks up the changes made by
// other instances.
type networkBans struct {
	mutex    sync.RWMutex
	networks []netip.Prefix
	asns     map[int]bool
}

// normalizePrefix masks the address range and turns an IPv4-mapped IPv6
// range into the IPv4 range, as the client addresses are matched as IPv4.
func normalizePrefix(p netip.Prefix) netip.Prefix {
	if p.Addr().Is4In6() && p.Bits() >= 96 {
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	return p.Masked()
}

// parseAddressOrPrefix parses an IP address, as the range of the address
// alone, or an address range.
func parseAddressOrPrefix(s string) (netip.Prefix, bool) {
	if addr, err := netip.ParseAddr(s); err == nil {
		addr = addr.Unmap()
		return netip.PrefixFrom(addr, addr.BitLen()), true
	}
	if prefix, err := netip.ParsePrefix(s); err == nil {
		return normalizePrefix(prefix), true
	}
	return netip.Prefix{}, false
}

// set replaces the bans.
func (b *networkBans) set(bans []ds.NetworkBan) {
	var networks []netip.Prefix
	asns := make(map[int]bool)
	for _, ban := range bans {
		if ban.Network != "" {
			if prefix, err := netip.ParsePrefix(ban.Network); err == nil {
				networks = append(networks, normalizePrefix(prefix))
			} else {
				slog.Error("unable to parse banned network", "network", ban.Network, "error", err)
			}
		}
		if ban.ASN > 0 {
			asns[ban.ASN] = true
		}
	}
	b.mutex.Lock()
	b.networks = networks
	b.asns = asns
	b.mutex.Unlock()
}

// match returns the ban that covers the autonomous system or the IP
// address or network, which may be empty, or an empty string if none
// does. A network is covered by a banned network that contains all of it.
func (b *networkBans) match(addressOrNetwork string, asn int) string {
	b.mutex.RLock()
	defer b.mutex.RUnlock()
	if asn > 0 && b.asns[asn] {
		return "AS" + strconv.Itoa(asn)
	}
	if len(b.networks) == 0 {
		return ""
	}
	prefix, ok := parseAddressOrPrefix(addressOrNetwork)
	if !ok {
		return ""
	}
	for _, banned := range b.networks {
		if banned.Bits() <= prefix.Bits() && banned.Contains(prefix.Addr()) {
			return banned.String()
		}
	}
	return ""
}

// reloadNetworkBans reads the network bans from the database.
func (h *HTTP) reloadNetworkBans() error {
	bans, err := h.dao.NetworkBan().GetAll()
	if err != nil {
		return err
	}
	h.networkBans.set(bans)
	return nil
}

// startNetworkBanUpdater reloads the network bans every minute, so that
// bans made on other instances take effect.
func (h *HTTP) startNetworkBanUpdater() {
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := h.reloadNetworkBans(); err != nil {
					slog.Error("unable to reload network bans", "error", err)
				}
			case <-h.stopChan:
				return
			}
		}
	}()
}

func (h *HTTP) viewAdminNetworkBans(w http.ResponseWriter, r *http.Request) {
	bans, err := h.dao.NetworkBan().GetAll()
	if err != nil {
		slog.Error("unable to get network bans", "error", err)
		http.Error(w, "Errno 840", http.StatusInternalServerError)
		return
	}

	if r.Header.Get("accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		out, err := json.MarshalIndent(map[string]any{"network_bans": bans}, "", "    ")
		if err != nil {
			slog.Error("failed to parse json", "error", err)
			http.Error(w, "Errno 841", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write(out)
		return
	}

	type Data struct {
		Bans []ds.NetworkBan
	}
	if err := h.renderTemplate(w, "admin_network_bans", Data{Bans: bans}); err != nil {
		slog.Error("failed to execute template", "error", err)
		http.Error(w, "Errno 842", http.StatusInternalServerError)
		return
	}
}

// banNetwork bans the address range in the network form value, or the
// autonomous system in the asn form value. The ASN may be given with or
// without the AS prefix.
func (h *HTTP) banNetwork(w http.ResponseWriter, r *http.Request) {
	network := strings.TrimSpace(r.FormValue("network"))
	asnValue := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(r.FormValue("asn"))), "AS")

	switch {
	case network != "" && asnValue != "":
		http.Error(w, "Give either a network or an ASN, not both", http.StatusBadRequest)
		return
	case network != "":
		prefix, err := netip.ParsePrefix(network)
		if err != nil {
			http.Error(w, "Invalid network, expected an address range such as 192.0.2.0/24", http.StatusBadRequest)
			return
		}
		prefix = normalizePrefix(prefix)
		if err := h.dao.NetworkBan().BanNetwork(prefix, remoteIP(r)); err != nil {
			slog.Error("unable to ban network", "network", network, "error", err)
			http.Error(w, "Errno 843", http.StatusInternalServerError)
			return
		}
		slog.Info("banned network", "network", prefix.String(), "banned_by", remoteIP(r))
	case asnValue != "":
		asn, err := strconv.Atoi(asnValue)
		if err != nil || asn <= 0 {
			http.Error(w, "Invalid ASN, expected a number such as 64496", http.StatusBadRequest)
			return
		}
		if err := h.dao.NetworkBan().BanASN(asn, remoteIP(r)); err != nil {
			slog.Error("unable to ban autonomous system", "asn", asn, "error", err)
			http.Error(w, "Errno 844", http.StatusInternalServerError)
			return
		}
		slog.Info("banned autonomous system", "asn", asn, "banned_by", remoteIP(r))
	default:
		http.Error(w, "Give a network or an ASN to ban", http.StatusBadRequest)
		return
	}

	if err := h.reloadNetworkBans(); err != nil {
		slog.Error("unable to reload network bans", "error", err)
		http.Error(w, "Errno 845", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/network-bans", http.StatusSeeOther)
}

func (h *HTTP) unbanNetwork(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, "Invalid ban id", http.StatusBadRequest)
		return
	}
	found, err := h.dao.NetworkBan().Unban(id)
	if err != nil {
		slog.Error("unable to remove network ban", "id", id, "error", err)
		http.Error(w, "Errno 846", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "Network ban not found", http.StatusNotFound)
		return
	}
	slog.Info("removed network ban", "id", id, "unbanned_by", remoteIP(r))

	if err := h.reloadNetworkBans(); err != nil {
		slog.Error("unable to reload network bans", "error", err)
		http.Error(w, "Errno 847", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/network-bans", http.StatusSeeOther)
}
