package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/espebra/filebin2/internal/ds"
)

func TestAdminOutliers(t *testing.T) {
	h := setupActionsHandler(t, nil)

	gatedUpload(t, h, "outlierspagebin", "Some.Show.S01E02.1080p.mkv", "content for the outlier pages")

	// Every view renders in every window, both as HTML and as JSON
	for _, view := range outlierViews {
		for _, window := range outlierWindows {
			path := "/admin/outliers/" + view.Key + "?window=" + window.Key
			rr := adminGet(h, path, "")
			if rr.Code != http.StatusOK {
				t.Errorf("Expected %s to give %d, got %d. Body: %s", path, http.StatusOK, rr.Code, rr.Body.String())
				continue
			}
			if !strings.Contains(rr.Body.String(), view.Title) {
				t.Errorf("Expected %s to contain the title %q", path, view.Title)
			}

			rr = adminGet(h, path+"&limit=10", "application/json")
			if rr.Code != http.StatusOK {
				t.Errorf("Expected JSON %s to give %d, got %d", path, http.StatusOK, rr.Code)
				continue
			}
			var out map[string]any
			if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
				t.Errorf("Expected valid JSON from %s: %v", path, err)
				continue
			}
			// Windows longer than the view allows are shortened
			want := window.Key
			if !view.Allows(window) {
				want = "6h"
				if view.maxWindow == 24*time.Hour {
					want = "24h"
				}
			}
			if out["view"] != view.Key || out["window"] != want || out["limit"] != float64(10) {
				t.Errorf("Expected view %q, window %q and limit 10 from %s, got %v, %v and %v", view.Key, want, path, out["view"], out["window"], out["limit"])
			}
		}
	}

	// The upload shows up as the top uploader and as a release name
	rr := adminGet(h, "/admin/outliers/clients", "")
	if !strings.Contains(rr.Body.String(), "/admin/ip/192.0.2.1") {
		t.Errorf("Expected the uploader to be listed. Body: %s", rr.Body.String())
	}
	rr = adminGet(h, "/admin/outliers/release-names", "")
	if !strings.Contains(rr.Body.String(), "Some.Show.S01E02.1080p.mkv") {
		t.Errorf("Expected the release name to be listed. Body: %s", rr.Body.String())
	}

	// A download shows up in the bins downloaded by many clients
	req := httptest.NewRequest(http.MethodGet, "/outlierspagebin/Some.Show.S01E02.1080p.mkv", nil)
	rr = httptest.NewRecorder()
	h.router.ServeHTTP(rr, req)
	if rr.Code >= http.StatusBadRequest {
		t.Fatalf("Expected the download to succeed, got %d. Body: %s", rr.Code, rr.Body.String())
	}
	rr = adminGet(h, "/admin/outliers/widely-downloaded", "")
	if !strings.Contains(rr.Body.String(), "/admin/bin/outlierspagebin") {
		t.Errorf("Expected the downloaded bin to be listed. Body: %s", rr.Body.String())
	}

	// An unknown window falls back to the default
	rr = adminGet(h, "/admin/outliers/clients?window=1y", "application/json")
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["window"] != defaultOutlierWindow {
		t.Errorf("Expected the default window %q, got %v", defaultOutlierWindow, out["window"])
	}

	// The default window is shortened for the views that do not allow it
	rr = adminGet(h, "/admin/outliers/duplicated", "application/json")
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["window"] != "6h" {
		t.Errorf("Expected the window to be shortened to 6h, got %v", out["window"])
	}
	rr = adminGet(h, "/admin/outliers/duplicated", "")
	if !strings.Contains(rr.Body.String(), `<option value="7d" disabled>`) {
		t.Errorf("Expected the 7 day window to be disabled. Body: %s", rr.Body.String())
	}

	// The section path redirects to the first view
	rr = adminGet(h, "/admin/outliers?window=6h", "")
	if rr.Code != http.StatusFound || rr.Header().Get("Location") != "/admin/outliers/clients?window=6h" {
		t.Errorf("Expected a redirect to the first view, got %d to %q", rr.Code, rr.Header().Get("Location"))
	}

	rr = adminGet(h, "/admin/outliers/unknown", "")
	if rr.Code != http.StatusNotFound {
		t.Errorf("Expected an unknown view to give %d, got %d", http.StatusNotFound, rr.Code)
	}
}

func TestNetworkBansMatch(t *testing.T) {
	var bans networkBans
	bans.set([]ds.NetworkBan{
		{Network: "192.0.2.0/24"},
		{Network: "2001:db8::/32"},
		{Network: "::ffff:203.0.113.0/120"},
		{ASN: 64496},
	})

	for _, c := range []struct {
		ip   string
		asn  int
		want string
	}{
		{"192.0.2.55", 0, "192.0.2.0/24"},
		{"::ffff:192.0.2.55", 0, "192.0.2.0/24"},
		{"2001:db8:1::1", 0, "2001:db8::/32"},
		{"203.0.113.9", 0, "203.0.113.0/24"},
		{"198.51.100.1", 64496, "AS64496"},
		{"198.51.100.1", 64497, ""},
		{"not an ip", 0, ""},
	} {
		if got := bans.match(c.ip, c.asn); got != c.want {
			t.Errorf("Expected %s in AS%d to match %q, got %q", c.ip, c.asn, c.want, got)
		}
	}

	for _, c := range []struct {
		network string
		asn     int
		want    string
	}{
		{"192.0.2.128/25", 0, "192.0.2.0/24"},
		{"192.0.0.0/16", 0, ""},
		{"198.51.100.0/24", 64496, "AS64496"},
		{"", 64496, "AS64496"},
		{"", 64497, ""},
	} {
		if got := bans.match(c.network, c.asn); got != c.want {
			t.Errorf("Expected %s in AS%d to match %q, got %q", c.network, c.asn, c.want, got)
		}
	}
}

func adminPostForm(h *HTTP, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", basicAuth(testAdminUser, testAdminPass))
	rr := httptest.NewRecorder()
	h.adminRouter.ServeHTTP(rr, req)
	return rr
}

func TestAdminNetworkBan(t *testing.T) {
	h := setupActionsHandler(t, nil)

	for _, form := range []url.Values{
		{},
		{"network": {"not a network"}},
		{"asn": {"ASx"}},
		{"asn": {"0"}},
		{"network": {"192.0.2.0/24"}, "asn": {"64496"}},
	} {
		if rr := adminPostForm(h, "/admin/network-bans", form); rr.Code != http.StatusBadRequest {
			t.Errorf("Expected %v to give %d, got %d", form, http.StatusBadRequest, rr.Code)
		}
	}

	// Ban the network of the test client, 192.0.2.1
	rr := adminPostForm(h, "/admin/network-bans", url.Values{"network": {"192.0.2.0/24"}})
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("Expected the ban to give %d, got %d. Body: %s", http.StatusSeeOther, rr.Code, rr.Body.String())
	}
	rr = httptest.NewRecorder()
	h.router.ServeHTTP(rr, uploadRequest("/networkbanbin/file.txt", "upload from a banned network"))
	if rr.Code != http.StatusForbidden {
		t.Errorf("Expected an upload from a banned network to give %d, got %d", http.StatusForbidden, rr.Code)
	}

	// Clients outside the network are not affected
	req := uploadRequest("/networkbanbin/file.txt", "upload from another network")
	req.RemoteAddr = "198.51.100.7:1234"
	rr = httptest.NewRecorder()
	h.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Errorf("Expected an upload from another network to give %d, got %d", http.StatusCreated, rr.Code)
	}

	// The IP page shows the network ban
	rr = adminGet(h, "/admin/ip/192.0.2.1", "application/json")
	var ip map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &ip); err != nil {
		t.Fatal(err)
	}
	if ip["network_ban"] != "192.0.2.0/24" {
		t.Errorf("Expected the IP page to show the network ban, got %v", ip["network_ban"])
	}

	rr = adminPostForm(h, "/admin/network-bans", url.Values{"asn": {"AS64496"}})
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("Expected the ASN ban to give %d, got %d. Body: %s", http.StatusSeeOther, rr.Code, rr.Body.String())
	}

	rr = adminGet(h, "/admin/network-bans", "")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "192.0.2.0/24") || !strings.Contains(rr.Body.String(), "AS64496") {
		t.Errorf("Expected the bans to be listed, got %d. Body: %s", rr.Code, rr.Body.String())
	}

	// Lift the network ban
	bans, err := h.dao.NetworkBan().GetAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, ban := range bans {
		if ban.Network == "" {
			continue
		}
		rr = adminPostForm(h, "/admin/network-bans/"+strconv.FormatInt(ban.ID, 10)+"/unban", nil)
		if rr.Code != http.StatusSeeOther {
			t.Fatalf("Expected the unban to give %d, got %d", http.StatusSeeOther, rr.Code)
		}
	}
	rr = httptest.NewRecorder()
	h.router.ServeHTTP(rr, uploadRequest("/networkbanbin/other.txt", "upload after the unban"))
	if rr.Code != http.StatusCreated {
		t.Errorf("Expected an upload after the unban to give %d, got %d. Body: %s", http.StatusCreated, rr.Code, rr.Body.String())
	}

	rr = adminPostForm(h, "/admin/network-bans/999999/unban", nil)
	if rr.Code != http.StatusNotFound {
		t.Errorf("Expected unbanning an unknown ban to give %d, got %d", http.StatusNotFound, rr.Code)
	}
}
