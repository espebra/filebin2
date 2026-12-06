package dbl

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/lib/pq"

	"github.com/espebra/filebin2/internal/ds"
)

// OutlierQueryTimeout limits each outlier query, so that a slow query gives
// an error instead of loading the database for long.
const OutlierQueryTimeout = 30 * time.Second

// OutlierDao finds the clients, files and bins that stand out from the
// normal use of the service within a time window.
type OutlierDao struct {
	db      *sql.DB
	metrics DBMetricsObserver
	// timeout overrides OutlierQueryTimeout if set.
	timeout time.Duration
}

// OutlierGroup selects how the uploads of a time window are grouped.
type OutlierGroup string

const (
	OutlierGroupIP      OutlierGroup = "ip"
	OutlierGroupNetwork OutlierGroup = "network"
	OutlierGroupASN     OutlierGroup = "asn"
)

// outlierGroupKeys maps each group to the column of the uploads it is
// grouped by. The columns are put into the SQL statement, so only the keys
// of this map are accepted.
var outlierGroupKeys = map[OutlierGroup]string{
	OutlierGroupIP:      "ip",
	OutlierGroupNetwork: "network",
	OutlierGroupASN:     "asn::text",
}

// ReleaseNamePattern matches file names that look like the names used when
// distributing films, TV series and other media, such as
// Some.Show.S01E02.1080p.WEB-DL.x264.mkv, and the parts of split archives.
// It is matched case insensitively, both by PostgreSQL and by Go.
const ReleaseNamePattern = `(^|[^a-z0-9])(s[0-9]{1,2}e[0-9]{1,3}|(480|576|720|1080|2160)[pi]|[xh]\.?26[45]|hevc|blu-?ray|(bd|br|dvd|web|hd)rip|web-?dl|hdtv|hdcam|xvid|divx|remux|yify|rarbg)([^a-z0-9]|$)|\.part[0-9]+\.rar$|\.r[0-9]{2}$|\.7z\.[0-9]{3}$`

// readOnly runs fn in a read-only transaction with a statement timeout. The
// query is also cancelled if ctx is, for instance when the admin closes the
// page.
func (d *OutlierDao) readOnly(ctx context.Context, fn func(tx *sql.Tx) error) error {
	timeout := d.timeout
	if timeout == 0 {
		timeout = OutlierQueryTimeout
	}
	tx, err := d.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", timeout.Milliseconds())); err != nil {
		return err
	}
	return fn(tx)
}

// uploadStatsSelect sums up the uploads of each client IP address from the
// file table, in the columns of upload_stats after the hour. A file is
// counted in the hour it was last uploaded to, so that a file that is
// overwritten is counted again. The files are selected by updated_at, which
// matches the given condition, in two parts that each can use an index: the
// files that are not deleted, and the files that were deleted after they
// were uploaded. Files whose last change was a delete are left out. The
// lower bound must be the lowest updated_at the condition matches.
func uploadStatsSelect(condition, lowerBound string) string {
	return `SELECT f.ip, COALESCE(c.network, ''), COALESCE(c.asn, 0),
			COALESCE(c.asn_organization, ''), COALESCE(c.country, ''),
			COUNT(*), COUNT(DISTINCT f.bin_id), SUM(fc.bytes), MAX(f.updated_at)
		FROM (
			SELECT ip, bin_id, sha256, updated_at FROM file
			WHERE deleted_at IS NULL AND (` + condition + `)
			UNION ALL
			SELECT ip, bin_id, sha256, updated_at FROM file
			WHERE deleted_at >= ` + lowerBound + ` AND deleted_at > updated_at AND (` + condition + `)
		) f
		JOIN file_content fc ON fc.sha256 = f.sha256
		LEFT JOIN client c ON c.ip = f.ip
		GROUP BY f.ip, c.network, c.asn, c.asn_organization, c.country`
}

// uploadsLiveLimit is how far back UploadsBy counts uploads from the file
// table after the last hour of the hourly upload totals. Counting further
// back is slow, which happens if the lurker is behind.
const uploadsLiveLimit = 2 * time.Hour

// UploadStatsHourTimeout limits the counting of an hour for the hourly
// upload totals, so that a slow hour does not hold up the lurker for long.
const UploadStatsHourTimeout = time.Minute

// UploadsBy ranks the uploaders of the files uploaded since the given time,
// grouped by client IP address, network or autonomous system, by the bytes
// they uploaded. The totals and the median cover every group, not only the
// listed ones. Uploads from clients that the lurker has removed are grouped
// under an empty network and ASN 0.
//
// The whole hours that are in upload_stats are read from there, and the
// rest of the window, normally the start of the window and the current
// hour, is counted from the file table. Counting older uploads from the
// file table is slow, so the uploads before the first hour of upload_stats
// are left out, or the uploads before the last hour if upload_stats is
// empty. The report tells where the counting started. If the hourly totals
// are behind, the uploads from the end of the totals up to uploadsLiveLimit
// ago are left out as well, and the report tells which.
func (d *OutlierDao) UploadsBy(ctx context.Context, group OutlierGroup, since time.Time, limit int) (report ds.UploadOutliers, err error) {
	key, found := outlierGroupKeys[group]
	if !found {
		return report, fmt.Errorf("unknown outlier group %q", group)
	}
	since = since.UTC()
	t0 := time.Now()
	err = d.readOnly(ctx, func(tx *sql.Tx) error {
		var first, last sql.NullTime
		if err := tx.QueryRowContext(ctx, "SELECT MIN(hour), MAX(hour) FROM upload_stats_hour").Scan(&first, &last); err != nil {
			return err
		}
		earliest := time.Now().UTC().Add(-time.Hour)
		if first.Valid {
			earliest = first.Time.UTC()
		}
		if since.Before(earliest) {
			since = earliest
		}
		report.CountedFrom = since

		// The hourly totals are used from the first whole hour of
		// the window up to the last hour that has been added.
		statsFrom := since.Truncate(time.Hour)
		if statsFrom.Before(since) {
			statsFrom = statsFrom.Add(time.Hour)
		}
		statsTo := statsFrom
		if last.Valid && last.Time.Add(time.Hour).After(statsFrom) {
			statsTo = last.Time.UTC().Add(time.Hour)
		}

		// The uploads after the hourly totals are counted from the
		// file table, but not further back than uploadsLiveLimit.
		liveFrom := statsTo
		if limit := time.Now().UTC().Add(-uploadsLiveLimit); liveFrom.Before(limit) {
			liveFrom = limit
			report.UncountedFrom = statsTo
			report.UncountedTo = liveFrom
		}

		sqlStatement := `
			WITH uploads AS (
				SELECT ip, network, asn, asn_organization, country, files, bins, bytes, last_upload_at
				FROM upload_stats
				WHERE hour >= $2 AND hour < $3
				UNION ALL
				` + uploadStatsSelect("(updated_at >= $1 AND updated_at < $2) OR updated_at >= $5", "$1") + `
			), grouped AS (
				SELECT ` + key + ` AS key,
					MIN(asn) AS asn, MIN(asn_organization) AS asn_organization,
					MIN(network) AS network, MIN(country) AS country,
					COUNT(DISTINCT ip) AS clients, SUM(files) AS files, SUM(bins) AS bins,
					SUM(bytes) AS bytes, MAX(last_upload_at) AS last_upload_at
				FROM uploads
				GROUP BY 1
			), totals AS (
				SELECT COUNT(*) AS groups, COALESCE(SUM(files), 0) AS files, COALESCE(SUM(bytes), 0) AS bytes,
					COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY bytes), 0) AS median_bytes
				FROM grouped
			)
			SELECT g.key, g.asn, g.asn_organization, g.network, g.country, g.clients, g.files, g.bins,
				g.bytes, g.last_upload_at, t.groups, t.files, t.bytes, t.median_bytes
			FROM grouped g CROSS JOIN totals t
			ORDER BY g.bytes DESC, g.files DESC, g.key
			LIMIT $4`
		rows, err := tx.QueryContext(ctx, sqlStatement, since, statsFrom, statsTo, limit, liveFrom)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var o ds.UploadOutlier
			err = rows.Scan(&o.Key, &o.ASN, &o.ASNOrganization, &o.Network, &o.Country, &o.Clients, &o.Files, &o.Bins,
				&o.Bytes, &o.LastUploadAt, &report.GroupCount, &report.Files, &report.Bytes, &report.MedianBytes)
			if err != nil {
				return err
			}
			o.LastUploadAt = o.LastUploadAt.UTC()
			o.LastUploadRelative = humanize.Time(o.LastUploadAt)
			o.BytesReadable = humanize.Bytes(o.Bytes)
			report.Groups = append(report.Groups, o)
		}
		return rows.Err()
	})
	observeQuery(d.metrics, "outlier_uploads_by_"+string(group), t0, err)
	if err != nil {
		return report, err
	}

	report.BytesReadable = humanize.Bytes(report.Bytes)
	report.MedianBytesReadable = humanize.Bytes(uint64(report.MedianBytes))
	var topTen uint64
	for i := range report.Groups {
		o := &report.Groups[i]
		if report.Bytes > 0 {
			o.ShareOfBytes = float64(o.Bytes) / float64(report.Bytes) * 100
		}
		if report.MedianBytes > 0 {
			o.MedianMultiple = float64(o.Bytes) / report.MedianBytes
		}
		if i < 10 {
			topTen += o.Bytes
		}
	}
	if report.Bytes > 0 {
		report.TopTenShareOfBytes = float64(topTen) / float64(report.Bytes) * 100
	}
	return report, nil
}

// UploadStatsHours returns the first and the last hour of the hourly upload
// totals.
func (d *OutlierDao) UploadStatsHours() (first, last time.Time, found bool, err error) {
	var firstHour, lastHour sql.NullTime
	t0 := time.Now()
	err = d.db.QueryRow("SELECT MIN(hour), MAX(hour) FROM upload_stats_hour").Scan(&firstHour, &lastHour)
	observeQuery(d.metrics, "outlier_upload_stats_hours", t0, err)
	if err != nil || !lastHour.Valid {
		return first, last, false, err
	}
	return firstHour.Time.UTC(), lastHour.Time.UTC(), true, nil
}

// AddUploadStatsHour adds the upload totals of each client IP address in
// the hour that starts at the given time. It reports false if the hour has
// already been added, for instance by the lurker of another instance.
func (d *OutlierDao) AddUploadStatsHour(hour time.Time) (added bool, err error) {
	hour = hour.UTC().Truncate(time.Hour)
	t0 := time.Now()
	defer func() { observeQuery(d.metrics, "outlier_add_upload_stats_hour", t0, err) }()

	tx, err := d.db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(fmt.Sprintf("SET LOCAL statement_timeout = %d", UploadStatsHourTimeout.Milliseconds())); err != nil {
		return false, err
	}
	res, err := tx.Exec("INSERT INTO upload_stats_hour (hour, aggregated_at) VALUES ($1, $2) ON CONFLICT (hour) DO NOTHING", hour, time.Now().UTC())
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	sqlStatement := `INSERT INTO upload_stats (ip, network, asn, asn_organization, country, files, bins, bytes, last_upload_at, hour)
		SELECT *, $1::timestamp FROM (` + uploadStatsSelect("updated_at >= $1 AND updated_at < $2", "$1") + `) s`
	if _, err = tx.Exec(sqlStatement, hour, hour.Add(time.Hour)); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// CleanUploadStats removes the hourly upload totals of the hours before the
// given time.
func (d *OutlierDao) CleanUploadStats(before time.Time) (count int64, err error) {
	t0 := time.Now()
	defer func() { observeQuery(d.metrics, "outlier_clean_upload_stats", t0, err) }()
	tx, err := d.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec("DELETE FROM upload_stats WHERE hour < $1", before.UTC())
	if err != nil {
		return 0, err
	}
	if _, err = tx.Exec("DELETE FROM upload_stats_hour WHERE hour < $1", before.UTC()); err != nil {
		return 0, err
	}
	if count, err = res.RowsAffected(); err != nil {
		return 0, err
	}
	return count, tx.Commit()
}

// IsQueryTimeout reports whether the error is from a query that was
// cancelled, for instance by the statement timeout.
func IsQueryTimeout(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "57014"
}

// outlierFileColumns selects a ds.OutlierFile, see scanOutlierFiles.
const outlierFileColumns = `f.bin_id, f.filename, f.sha256, fc.mime, fc.bytes, f.downloads, fc.in_storage, fc.blocked, f.ip,
	COALESCE(c.network, ''), COALESCE(c.asn, 0), COALESCE(c.asn_organization, ''), f.created_at
	FROM file f
	JOIN file_content fc ON fc.sha256 = f.sha256
	LEFT JOIN client c ON c.ip = f.ip`

// ReleaseNames returns the files created since the given time whose names
// match ReleaseNamePattern, largest first.
func (d *OutlierDao) ReleaseNames(ctx context.Context, since time.Time, limit int) (files []ds.OutlierFile, err error) {
	sqlStatement := `SELECT ` + outlierFileColumns + `
		WHERE f.created_at >= $1 AND f.deleted_at IS NULL AND f.filename ~* $2
		ORDER BY fc.bytes DESC, f.created_at DESC
		LIMIT $3`
	t0 := time.Now()
	err = d.readOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, sqlStatement, since.UTC(), ReleaseNamePattern, limit)
		if err != nil {
			return err
		}
		files, err = scanOutlierFiles(rows)
		return err
	})
	observeQuery(d.metrics, "outlier_release_names", t0, err)
	return files, err
}

// Undownloaded returns the files created since the given time that are in
// storage and have never been downloaded, largest first. Large files that
// nobody downloads are typical of using the service as free backup or
// dumping storage.
func (d *OutlierDao) Undownloaded(ctx context.Context, since time.Time, limit int) (files []ds.OutlierFile, err error) {
	sqlStatement := `SELECT ` + outlierFileColumns + `
		WHERE f.created_at >= $1 AND f.deleted_at IS NULL AND f.downloads = 0 AND fc.in_storage
		ORDER BY fc.bytes DESC, f.created_at DESC
		LIMIT $2`
	t0 := time.Now()
	err = d.readOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, sqlStatement, since.UTC(), limit)
		if err != nil {
			return err
		}
		files, err = scanOutlierFiles(rows)
		return err
	})
	observeQuery(d.metrics, "outlier_undownloaded", t0, err)
	return files, err
}

func scanOutlierFiles(rows *sql.Rows) (files []ds.OutlierFile, err error) {
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var f ds.OutlierFile
		err = rows.Scan(&f.BinID, &f.Filename, &f.SHA256, &f.Mime, &f.Bytes, &f.Downloads, &f.InStorage, &f.Blocked, &f.IP,
			&f.Network, &f.ASN, &f.ASNOrganization, &f.CreatedAt)
		if err != nil {
			return files, err
		}
		f.CreatedAt = f.CreatedAt.UTC()
		f.CreatedAtRelative = humanize.Time(f.CreatedAt)
		f.BytesReadable = humanize.Bytes(f.Bytes)
		files = append(files, f)
	}
	if err = rows.Err(); err != nil {
		return files, err
	}
	return files, nil
}

// DuplicatedContent returns the content that was uploaded to more than one
// bin since the given time, the content in the most bins first. The same
// content in many bins is typical of a file that is being distributed. The
// files are grouped before the content is looked up, so that only the
// duplicated content is read from file_content.
func (d *OutlierDao) DuplicatedContent(ctx context.Context, since time.Time, limit int) (contents []ds.OutlierContent, err error) {
	sqlStatement := `
		WITH duplicated AS (
			SELECT sha256, COUNT(*) AS files, COUNT(DISTINCT bin_id) AS bins, COUNT(DISTINCT ip) AS clients,
				SUM(downloads) AS downloads, MIN(filename) AS example_filename, MAX(created_at) AS last_upload_at
			FROM file
			WHERE created_at >= $1
			GROUP BY sha256
			HAVING COUNT(DISTINCT bin_id) > 1
		)
		SELECT d.sha256, fc.mime, fc.bytes, fc.in_storage, fc.blocked,
			d.files, d.bins, d.clients, d.downloads, d.example_filename, d.last_upload_at
		FROM duplicated d
		JOIN file_content fc ON fc.sha256 = d.sha256
		WHERE fc.bytes > 0
		ORDER BY d.bins DESC, fc.bytes DESC
		LIMIT $2`
	t0 := time.Now()
	err = d.readOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, sqlStatement, since.UTC(), limit)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var c ds.OutlierContent
			err = rows.Scan(&c.SHA256, &c.Mime, &c.Bytes, &c.InStorage, &c.Blocked, &c.Files, &c.Bins, &c.Clients,
				&c.Downloads, &c.ExampleFilename, &c.LastUploadAt)
			if err != nil {
				return err
			}
			c.LastUploadAt = c.LastUploadAt.UTC()
			c.LastUploadRelative = humanize.Time(c.LastUploadAt)
			c.BytesReadable = humanize.Bytes(c.Bytes)
			contents = append(contents, c)
		}
		return rows.Err()
	})
	observeQuery(d.metrics, "outlier_duplicated_content", t0, err)
	return contents, err
}

// WidelyDownloaded returns the bins whose files were downloaded by the most
// distinct client IP addresses since the given time. A bin downloaded by
// many clients is typical of a file being distributed to the public.
func (d *OutlierDao) WidelyDownloaded(ctx context.Context, since time.Time, limit int) (bins []ds.OutlierBin, err error) {
	sqlStatement := `
		WITH downloads AS (
			SELECT bin_id, COUNT(*) AS downloads, COUNT(DISTINCT ip) AS clients, MAX(timestamp) AS last_download_at
			FROM transaction
			WHERE timestamp >= $1 AND method = 'GET' AND status < 400
				AND (filename <> '' OR path LIKE '/archive/%')
			GROUP BY bin_id
			ORDER BY clients DESC, downloads DESC, bin_id
			LIMIT $2
		)
		SELECT d.bin_id, d.downloads, d.clients, d.last_download_at, s.files, COALESCE(s.bytes, 0)
		FROM downloads d
		CROSS JOIN LATERAL (
			SELECT COUNT(*) AS files, SUM(fc.bytes) AS bytes
			FROM file f
			JOIN file_content fc ON fc.sha256 = f.sha256
			WHERE f.bin_id = d.bin_id AND f.deleted_at IS NULL
		) s
		ORDER BY d.clients DESC, d.downloads DESC, d.bin_id`
	t0 := time.Now()
	err = d.readOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, sqlStatement, since.UTC(), limit)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var b ds.OutlierBin
			if err := rows.Scan(&b.BinID, &b.Downloads, &b.Clients, &b.LastDownloadAt, &b.Files, &b.Bytes); err != nil {
				return err
			}
			b.LastDownloadAt = b.LastDownloadAt.UTC()
			b.LastDownloadRelative = humanize.Time(b.LastDownloadAt)
			b.BytesReadable = humanize.Bytes(b.Bytes)
			bins = append(bins, b)
		}
		return rows.Err()
	})
	observeQuery(d.metrics, "outlier_widely_downloaded", t0, err)
	return bins, err
}
