package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"github.com/espebra/filebin2/internal/dbl"
	"github.com/espebra/filebin2/internal/ds"
)

// outlierWindow is a time window that the outliers are looked for in,
// counted back from now.
type outlierWindow struct {
	Key      string
	Title    string
	duration time.Duration
}

var outlierWindows = []outlierWindow{
	{Key: "1h", Title: "Last hour", duration: time.Hour},
	{Key: "6h", Title: "Last 6 hours", duration: 6 * time.Hour},
	{Key: "24h", Title: "Last 24 hours", duration: 24 * time.Hour},
	{Key: "7d", Title: "Last 7 days", duration: 7 * 24 * time.Hour},
}

const defaultOutlierWindow = "24h"

// parseOutlierWindow returns the window in the window query parameter, or
// the default window if it is missing or unknown. A window that is longer
// than the view allows is shortened to the longest window it allows.
func parseOutlierWindow(r *http.Request, view outlierView) outlierWindow {
	key := r.URL.Query().Get("window")
	var window, def, longest outlierWindow
	for _, w := range outlierWindows {
		if w.Key == key {
			window = w
		}
		if w.Key == defaultOutlierWindow {
			def = w
		}
		if view.Allows(w) {
			longest = w
		}
	}
	if window.Key == "" {
		window = def
	}
	if !view.Allows(window) {
		window = longest
	}
	return window
}

// outlierView is one of the pages of outliers. Each page runs a single
// query, so that a slow query only slows down its own page.
type outlierView struct {
	Key         string
	Title       string
	Description string
	// Kind selects the table of the template: uploads, files, content or
	// bins.
	Kind string
	// maxWindow is the longest window the view allows, as the queries
	// that count from the large tables are too slow for longer windows.
	// Zero allows every window.
	maxWindow time.Duration
	errno     int
	query     func(h *HTTP, ctx context.Context, since time.Time, limit int) (any, error)
}

// Allows reports whether the view allows the window.
func (v outlierView) Allows(w outlierWindow) bool {
	return v.maxWindow == 0 || w.duration <= v.maxWindow
}

// uploadsQuery ranks the uploaders of the window and marks the ones that
// are banned, by network or by ASN.
func uploadsQuery(group dbl.OutlierGroup) func(h *HTTP, ctx context.Context, since time.Time, limit int) (any, error) {
	return func(h *HTTP, ctx context.Context, since time.Time, limit int) (any, error) {
		report, err := h.dao.Outlier().UploadsBy(ctx, group, since, limit)
		if err != nil {
			return nil, err
		}
		for i := range report.Groups {
			o := &report.Groups[i]
			switch group {
			case dbl.OutlierGroupIP:
				o.Banned = h.networkBans.match(o.Key, o.ASN) != ""
			case dbl.OutlierGroupNetwork:
				o.Banned = h.networkBans.match(o.Network, o.ASN) != ""
			case dbl.OutlierGroupASN:
				o.Banned = h.networkBans.match("", o.ASN) != ""
			}
		}
		return report, nil
	}
}

var outlierViews = []outlierView{
	{
		Key:         "clients",
		Title:       "Uploads by client IP",
		Description: "The client IP addresses that uploaded the most bytes in the time window.",
		Kind:        "uploads",
		errno:       850,
		query:       uploadsQuery(dbl.OutlierGroupIP),
	},
	{
		Key:         "networks",
		Title:       "Uploads by network",
		Description: "The networks that uploaded the most bytes in the time window. Uploaders that spread out across the addresses of a network show up here even if each address uploads little.",
		Kind:        "uploads",
		errno:       851,
		query:       uploadsQuery(dbl.OutlierGroupNetwork),
	},
	{
		Key:         "asns",
		Title:       "Uploads by ASN",
		Description: "The autonomous systems that uploaded the most bytes in the time window.",
		Kind:        "uploads",
		errno:       852,
		query:       uploadsQuery(dbl.OutlierGroupASN),
	},
	{
		Key:         "release-names",
		Title:       "Media release names",
		Description: "Files with names that look like media releases, such as S01E02, 1080p, x264, WEB-DL and BluRay, or parts of split archives. These are often copyrighted films and TV series.",
		Kind:        "files",
		maxWindow:   24 * time.Hour,
		errno:       853,
		query: func(h *HTTP, ctx context.Context, since time.Time, limit int) (any, error) {
			return h.dao.Outlier().ReleaseNames(ctx, since, limit)
		},
	},
	{
		Key:         "undownloaded",
		Title:       "Never downloaded",
		Description: "The largest files in storage that have never been downloaded. These are often used as free backup or dumping storage.",
		Kind:        "files",
		maxWindow:   24 * time.Hour,
		errno:       854,
		query: func(h *HTTP, ctx context.Context, since time.Time, limit int) (any, error) {
			return h.dao.Outlier().Undownloaded(ctx, since, limit)
		},
	},
	{
		Key:         "duplicated",
		Title:       "Same content in many bins",
		Description: "Content that was uploaded to more than one bin. The same file in many bins is often being distributed.",
		Kind:        "content",
		maxWindow:   6 * time.Hour,
		errno:       855,
		query: func(h *HTTP, ctx context.Context, since time.Time, limit int) (any, error) {
			return h.dao.Outlier().DuplicatedContent(ctx, since, limit)
		},
	},
	{
		Key:         "widely-downloaded",
		Title:       "Downloaded by many clients",
		Description: "The bins downloaded by the most distinct client IP addresses. These are often being shared publicly, for instance on forums.",
		Kind:        "bins",
		maxWindow:   6 * time.Hour,
		errno:       856,
		query: func(h *HTTP, ctx context.Context, since time.Time, limit int) (any, error) {
			return h.dao.Outlier().WidelyDownloaded(ctx, since, limit)
		},
	},
}

// outlierViewPattern returns the route pattern that matches the keys of the
// views, so that unknown views are not routed.
func outlierViewPattern() string {
	keys := make([]string, 0, len(outlierViews))
	for _, v := range outlierViews {
		keys = append(keys, v.Key)
	}
	return strings.Join(keys, "|")
}

// redirectAdminOutliers redirects to the first view, keeping the query
// string.
func (h *HTTP) redirectAdminOutliers(w http.ResponseWriter, r *http.Request) {
	redirectKeepingQuery(w, r, "/admin/outliers/"+outlierViews[0].Key)
}

func (h *HTTP) viewAdminOutliers(w http.ResponseWriter, r *http.Request) {
	key := mux.Vars(r)["view"]
	var view outlierView
	for _, v := range outlierViews {
		if v.Key == key {
			view = v
		}
	}
	if view.Key == "" {
		http.NotFound(w, r)
		return
	}
	window := parseOutlierWindow(r, view)
	limit := parseLimit(r, 25)
	since := time.Now().Add(-window.duration)

	items, err := view.query(h, r.Context(), since, limit)
	if err != nil {
		slog.Error("unable to get outliers", "view", view.Key, "window", window.Key, "error", err)
		if dbl.IsQueryTimeout(err) {
			http.Error(w, fmt.Sprintf("Errno %d: the query took longer than %s, try a shorter time window", view.errno, dbl.OutlierQueryTimeout), http.StatusServiceUnavailable)
			return
		}
		http.Error(w, fmt.Sprintf("Errno %d", view.errno), http.StatusInternalServerError)
		return
	}

	if r.Header.Get("accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		out, err := json.MarshalIndent(map[string]any{
			"view":   view.Key,
			"window": window.Key,
			"since":  since.UTC(),
			"limit":  limit,
			"items":  items,
		}, "", "    ")
		if err != nil {
			slog.Error("failed to parse json", "error", err)
			http.Error(w, "Errno 857", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write(out)
		return
	}

	type Data struct {
		Views   []outlierView
		View    outlierView
		Windows []outlierWindow
		Window  outlierWindow
		Since   time.Time
		Limit   int
		Uploads ds.UploadOutliers
		Items   any
	}
	data := Data{
		Views:   outlierViews,
		View:    view,
		Windows: outlierWindows,
		Window:  window,
		Since:   since.UTC(),
		Limit:   limit,
		Items:   items,
	}
	if report, ok := items.(ds.UploadOutliers); ok {
		data.Uploads = report
	}
	if err := h.renderTemplate(w, "admin_outliers", data); err != nil {
		slog.Error("failed to execute template", "error", err)
		http.Error(w, "Errno 858", http.StatusInternalServerError)
		return
	}
}
