package dbl

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/espebra/filebin2/internal/ds"
)

// insertOutlierFile uploads a file of the given size from the IP address.
// Content with the same seed is shared between files.
func insertOutlierFile(t *testing.T, dao DAO, bin, filename, ip string, bytes uint64, seed int) {
	t.Helper()
	if _, err := dao.Bin().Insert(&ds.Bin{Id: bin}); err != nil {
		t.Fatal(err)
	}
	file := &ds.File{
		Bin:      bin,
		Filename: filename,
		Bytes:    bytes,
		SHA256:   fmt.Sprintf("%064x", seed),
		IP:       ip,
	}
	if err := ensureFileContent(dao, file); err != nil {
		t.Fatal(err)
	}
	if _, err := dao.File().Insert(file); err != nil {
		t.Fatal(err)
	}
}

func TestOutlierUploadsBy(t *testing.T) {
	dao, err := tearUp()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tearDown(dao) }()

	for _, c := range []ds.Client{
		{IP: "192.0.2.1", ASN: 64496, Network: "192.0.2.0/24"},
		{IP: "192.0.2.2", ASN: 64496, Network: "192.0.2.0/24"},
		{IP: "198.51.100.1", ASN: 64497, Network: "198.51.100.0/24"},
	} {
		if _, err := dao.Client().RecordActivity(&c); err != nil {
			t.Fatal(err)
		}
	}

	// One client uploads far more than the others
	insertOutlierFile(t, dao, "outlierbin1", "a", "192.0.2.1", 1000, 1)
	insertOutlierFile(t, dao, "outlierbin1", "b", "192.0.2.1", 1000, 2)
	insertOutlierFile(t, dao, "outlierbin2", "c", "192.0.2.2", 100, 3)
	insertOutlierFile(t, dao, "outlierbin3", "d", "198.51.100.1", 300, 4)

	since := time.Now().Add(-time.Hour)
	report, err := dao.Outlier().UploadsBy(context.Background(), OutlierGroupIP, since, 10)
	if err != nil {
		t.Fatal(err)
	}
	if report.GroupCount != 3 || report.Files != 4 || report.Bytes != 2400 {
		t.Errorf("Expected 3 groups, 4 files and 2400 bytes, got %d, %d and %d", report.GroupCount, report.Files, report.Bytes)
	}
	if report.MedianBytes != 300 {
		t.Errorf("Expected a median of 300 bytes, got %f", report.MedianBytes)
	}
	if len(report.Groups) != 3 {
		t.Fatalf("Expected 3 groups, got %d", len(report.Groups))
	}
	top := report.Groups[0]
	if top.Key != "192.0.2.1" || top.Bytes != 2000 || top.Files != 2 || top.Bins != 1 {
		t.Errorf("Expected 192.0.2.1 with 2000 bytes in 2 files and 1 bin first, got %+v", top)
	}
	if top.ShareOfBytes < 83.3 || top.ShareOfBytes > 83.4 {
		t.Errorf("Expected a share of 83.3%%, got %f", top.ShareOfBytes)
	}
	if top.MedianMultiple < 6.66 || top.MedianMultiple > 6.67 {
		t.Errorf("Expected 6.67 times the median, got %f", top.MedianMultiple)
	}

	// The limit leaves the totals of the window unchanged
	report, err = dao.Outlier().UploadsBy(context.Background(), OutlierGroupIP, since, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Groups) != 1 || report.GroupCount != 3 || report.Bytes != 2400 {
		t.Errorf("Expected 1 of 3 groups with 2400 bytes in total, got %d of %d with %d", len(report.Groups), report.GroupCount, report.Bytes)
	}

	// The clients of a network are grouped together
	report, err = dao.Outlier().UploadsBy(context.Background(), OutlierGroupNetwork, since, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Groups) != 2 || report.Groups[0].Key != "192.0.2.0/24" || report.Groups[0].Clients != 2 || report.Groups[0].Bytes != 2100 {
		t.Errorf("Expected 192.0.2.0/24 with 2 clients and 2100 bytes first, got %+v", report.Groups)
	}

	report, err = dao.Outlier().UploadsBy(context.Background(), OutlierGroupASN, since, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Groups) != 2 || report.Groups[0].ASN != 64496 || report.Groups[0].Key != "64496" {
		t.Errorf("Expected AS64496 first, got %+v", report.Groups)
	}

	// Uploads before the window are left out
	report, err = dao.Outlier().UploadsBy(context.Background(), OutlierGroupIP, time.Now().Add(time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Groups) != 0 || report.Bytes != 0 {
		t.Errorf("Expected no uploads in the future, got %+v", report)
	}

	if _, err := dao.Outlier().UploadsBy(context.Background(), "unknown", since, 10); err == nil {
		t.Error("Expected an error for an unknown group")
	}
}

func TestOutlierUploadsOverwritten(t *testing.T) {
	dao, err := tearUp()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tearDown(dao) }()

	insertOutlierFile(t, dao, "overwritebin", "a", "192.0.2.1", 1000, 1)
	insertOutlierFile(t, dao, "overwritebin", "b", "192.0.2.1", 200, 2)
	insertOutlierFile(t, dao, "overwritebin", "c", "192.0.2.1", 300, 3)

	// The upload of a and b was an hour before the window
	before := time.Now().UTC().Add(-2 * time.Hour)
	if _, err := dao.db.Exec("UPDATE file SET created_at = $1, updated_at = $1 WHERE bin_id = 'overwritebin' AND filename IN ('a', 'b')", before); err != nil {
		t.Fatal(err)
	}

	// a is overwritten from another IP address within the window
	file, found, err := dao.File().GetByName("overwritebin", "a")
	if err != nil || !found {
		t.Fatalf("Expected to find the file, got %t and %v", found, err)
	}
	file.SHA256 = fmt.Sprintf("%064x", 4)
	file.Bytes = 5000
	file.IP = "198.51.100.1"
	if err := ensureFileContent(dao, &file); err != nil {
		t.Fatal(err)
	}
	if err := dao.File().Update(&file); err != nil {
		t.Fatal(err)
	}

	// c is deleted, which is not an upload, and b is deleted after its
	// upload, which leaves its upload before the window
	file, _, err = dao.File().GetByName("overwritebin", "c")
	if err != nil {
		t.Fatal(err)
	}
	_ = file.DeletedAt.Scan(time.Now().UTC())
	if err := dao.File().Update(&file); err != nil {
		t.Fatal(err)
	}
	if _, err := dao.db.Exec("UPDATE file SET deleted_at = $1 WHERE bin_id = 'overwritebin' AND filename = 'b'", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	report, err := dao.Outlier().UploadsBy(context.Background(), OutlierGroupIP, time.Now().Add(-time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if report.Bytes != 5000 || len(report.Groups) != 1 || report.Groups[0].Key != "198.51.100.1" {
		t.Errorf("Expected only the overwrite of 5000 bytes from 198.51.100.1, got %+v", report)
	}

	// A file that was deleted after an upload within the window is counted
	file, _, err = dao.File().GetByName("overwritebin", "c")
	if err != nil {
		t.Fatal(err)
	}
	_ = file.DeletedAt.Scan(nil)
	if err := dao.File().Update(&file); err != nil {
		t.Fatal(err)
	}
	if _, err := dao.db.Exec("UPDATE file SET deleted_at = NOW() + INTERVAL '1 second' WHERE bin_id = 'overwritebin' AND filename = 'c'"); err != nil {
		t.Fatal(err)
	}
	report, err = dao.Outlier().UploadsBy(context.Background(), OutlierGroupIP, time.Now().Add(-time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if report.Bytes != 5300 {
		t.Errorf("Expected the deleted upload to be counted, got %d bytes", report.Bytes)
	}
}

func TestOutlierFiles(t *testing.T) {
	dao, err := tearUp()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tearDown(dao) }()

	insertOutlierFile(t, dao, "releasebin", "Some.Show.S01E02.1080p.WEB-DL.x264.mkv", "192.0.2.1", 5000, 1)
	insertOutlierFile(t, dao, "releasebin", "holiday-photo.jpg", "192.0.2.1", 7000, 2)
	insertOutlierFile(t, dao, "otherbin", "copy.mkv", "192.0.2.2", 5000, 1)
	insertOutlierFile(t, dao, "thirdbin", "again.mkv", "192.0.2.3", 5000, 1)

	since := time.Now().Add(-time.Hour)
	files, err := dao.Outlier().ReleaseNames(context.Background(), since, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Filename != "Some.Show.S01E02.1080p.WEB-DL.x264.mkv" {
		t.Errorf("Expected the release name only, got %+v", files)
	}

	// None of the files are downloaded, the largest comes first
	files, err = dao.Outlier().Undownloaded(context.Background(), since, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 4 || files[0].Filename != "holiday-photo.jpg" {
		t.Errorf("Expected 4 files with the largest first, got %+v", files)
	}

	contents, err := dao.Outlier().DuplicatedContent(context.Background(), since, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(contents) != 1 || contents[0].Bins != 3 || contents[0].Clients != 3 || contents[0].SHA256 != fmt.Sprintf("%064x", 1) {
		t.Errorf("Expected the content shared by 3 bins, got %+v", contents)
	}

	bins, err := dao.Outlier().WidelyDownloaded(context.Background(), since, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(bins) != 0 {
		t.Errorf("Expected no downloaded bins, got %+v", bins)
	}
}

func TestUploadStats(t *testing.T) {
	dao, err := tearUp()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tearDown(dao) }()

	client := ds.Client{IP: "192.0.2.1", ASN: 64496, Network: "192.0.2.0/24"}
	if _, err := dao.Client().RecordActivity(&client); err != nil {
		t.Fatal(err)
	}
	insertOutlierFile(t, dao, "statsbin", "a", "192.0.2.1", 1000, 1)
	insertOutlierFile(t, dao, "statsbin", "b", "192.0.2.1", 500, 2)

	now := time.Now().UTC()
	hour := now.Truncate(time.Hour)
	if _, _, found, err := dao.Outlier().UploadStatsHours(); err != nil || found {
		t.Fatalf("Expected no hours to be added yet, got %t and %v", found, err)
	}

	// The hour is added once
	added, err := dao.Outlier().AddUploadStatsHour(now)
	if err != nil || !added {
		t.Fatalf("Expected the hour to be added, got %t and %v", added, err)
	}
	added, err = dao.Outlier().AddUploadStatsHour(now)
	if err != nil || added {
		t.Fatalf("Expected the hour not to be added twice, got %t and %v", added, err)
	}
	_, last, found, err := dao.Outlier().UploadStatsHours()
	if err != nil || !found || !last.Equal(hour) {
		t.Fatalf("Expected the last hour to be %s, got %s, %t and %v", hour, last, found, err)
	}
	var files, bins, bytes uint64
	var network string
	var asn int
	err = dao.db.QueryRow("SELECT files, bins, bytes, network, asn FROM upload_stats WHERE hour = $1 AND ip = '192.0.2.1'", hour).Scan(&files, &bins, &bytes, &network, &asn)
	if err != nil {
		t.Fatal(err)
	}
	if files != 2 || bins != 1 || bytes != 1500 || network != "192.0.2.0/24" || asn != 64496 {
		t.Errorf("Expected 2 files in 1 bin with 1500 bytes from 192.0.2.0/24 in AS64496, got %d, %d, %d, %s and %d", files, bins, bytes, network, asn)
	}

	// An earlier hour in the window is read from the hourly totals, and
	// the uploads of the added hour are not counted twice
	earlier := hour.Add(-2 * time.Hour)
	if _, err := dao.db.Exec("INSERT INTO upload_stats_hour (hour, aggregated_at) VALUES ($1, $1)", earlier); err != nil {
		t.Fatal(err)
	}
	if _, err := dao.db.Exec("INSERT INTO upload_stats (hour, ip, network, asn, asn_organization, country, files, bins, bytes, last_upload_at) VALUES ($1, '198.51.100.9', '198.51.100.0/24', 64497, '', '', 3, 2, 5000, $1)", earlier); err != nil {
		t.Fatal(err)
	}
	report, err := dao.Outlier().UploadsBy(context.Background(), OutlierGroupIP, now.Add(-3*time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if report.Bytes != 6500 || report.Files != 5 || len(report.Groups) != 2 || report.Groups[0].Key != "198.51.100.9" {
		t.Errorf("Expected 6500 bytes in 5 files with 198.51.100.9 first, got %+v", report)
	}

	// The uploads before the first hour of the totals are left out
	report, err = dao.Outlier().UploadsBy(context.Background(), OutlierGroupIP, now.Add(-7*24*time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if !report.CountedFrom.Equal(earlier) || report.Bytes != 6500 {
		t.Errorf("Expected 6500 bytes counted from %s, got %d from %s", earlier, report.Bytes, report.CountedFrom)
	}

	// A window that starts after the earlier hour leaves it out
	report, err = dao.Outlier().UploadsBy(context.Background(), OutlierGroupIP, earlier.Add(time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	if report.Bytes != 1500 || len(report.Groups) != 1 {
		t.Errorf("Expected only the 1500 bytes of the last hour, got %+v", report)
	}

	// Hours that are behind leave out the uploads between the last hour
	// and the live counting
	old := hour.Add(-24 * time.Hour)
	if _, err := dao.db.Exec("DELETE FROM upload_stats_hour"); err != nil {
		t.Fatal(err)
	}
	if _, err := dao.db.Exec("INSERT INTO upload_stats_hour (hour, aggregated_at) VALUES ($1, $1)", old); err != nil {
		t.Fatal(err)
	}
	report, err = dao.Outlier().UploadsBy(context.Background(), OutlierGroupIP, now.Add(-7*24*time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if !report.UncountedFrom.Equal(old.Add(time.Hour)) || report.UncountedTo.Before(now.Add(-uploadsLiveLimit-time.Minute)) || report.Bytes != 1500 {
		t.Errorf("Expected 1500 bytes with the uploads from %s left out, got %d with %s to %s", old.Add(time.Hour), report.Bytes, report.UncountedFrom, report.UncountedTo)
	}
	if _, err := dao.db.Exec("DELETE FROM upload_stats_hour WHERE hour = $1", old); err != nil {
		t.Fatal(err)
	}
	if _, err := dao.db.Exec("INSERT INTO upload_stats_hour (hour, aggregated_at) VALUES ($1, $1), ($2, $2)", earlier, hour); err != nil {
		t.Fatal(err)
	}

	// The hours before the given time are removed
	count, err := dao.Outlier().CleanUploadStats(hour)
	if err != nil || count != 1 {
		t.Errorf("Expected 1 row to be removed, got %d and %v", count, err)
	}
	if first, last, _, _ := dao.Outlier().UploadStatsHours(); !first.Equal(hour) || !last.Equal(hour) {
		t.Errorf("Expected only the last hour to be kept, got %s to %s", first, last)
	}
}

func TestOutlierQueryLimits(t *testing.T) {
	dao, err := tearUp()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tearDown(dao) }()

	d := &OutlierDao{db: dao.db, timeout: 50 * time.Millisecond}
	err = d.readOnly(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("SELECT pg_sleep(1)")
		return err
	})
	if !IsQueryTimeout(err) {
		t.Errorf("Expected a statement timeout, got %v", err)
	}

	err = d.readOnly(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM network_ban")
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("Expected writes to be rejected, got %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := dao.Outlier().ReleaseNames(ctx, time.Now(), 10); err == nil {
		t.Error("Expected a cancelled query to fail")
	}
}

func TestReleaseNamePattern(t *testing.T) {
	re := regexp.MustCompile("(?i)" + ReleaseNamePattern)
	for name, want := range map[string]bool{
		"Some.Show.S01E02.mkv":            true,
		"movie_2019_1080p_bluray.mp4":     true,
		"Film.2020.2160p.HEVC.mkv":        true,
		"film.dvdrip.xvid.avi":            true,
		"Show s1e10 WEBRip.mp4":           true,
		"archive.part01.rar":              true,
		"archive.r00":                     true,
		"backup.7z.001":                   true,
		"report-2024.pdf":                 false,
		"IMG_1080.jpg":                    false,
		"invoices1080pages.pdf":           false,
		"screenshot.png":                  false,
		"archive.rar":                     false,
		"notes-season-planning.docx":      false,
		"Business plan S01 E02 draft.txt": false,
	} {
		if got := re.MatchString(name); got != want {
			t.Errorf("Expected %q to match %t, got %t", name, want, got)
		}
	}
}

func TestNetworkBan(t *testing.T) {
	dao, err := tearUp()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tearDown(dao) }()

	// Host bits are dropped
	if err := dao.NetworkBan().BanNetwork(netip.MustParsePrefix("192.0.2.17/24"), "203.0.113.1"); err != nil {
		t.Fatal(err)
	}
	if err := dao.NetworkBan().BanNetwork(netip.MustParsePrefix("192.0.2.0/24"), "203.0.113.2"); err != nil {
		t.Fatalf("Expected banning a banned network to succeed: %s", err)
	}
	if err := dao.NetworkBan().BanASN(64496, "203.0.113.1"); err != nil {
		t.Fatal(err)
	}
	if err := dao.NetworkBan().BanASN(0, "203.0.113.1"); err == nil {
		t.Error("Expected an error when banning ASN 0")
	}

	bans, err := dao.NetworkBan().GetAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(bans) != 2 {
		t.Fatalf("Expected 2 bans, got %+v", bans)
	}
	var network ds.NetworkBan
	for _, ban := range bans {
		if ban.Network != "" {
			network = ban
		}
	}
	if network.Network != "192.0.2.0/24" || network.BannedBy != "203.0.113.1" || network.Target() != "192.0.2.0/24" {
		t.Errorf("Expected the first ban of 192.0.2.0/24 to be kept, got %+v", network)
	}

	found, err := dao.NetworkBan().Unban(network.ID)
	if err != nil || !found {
		t.Fatalf("Expected the ban to be removed, got %t and %v", found, err)
	}
	found, err = dao.NetworkBan().Unban(network.ID)
	if err != nil || found {
		t.Errorf("Expected the removed ban to be gone, got %t and %v", found, err)
	}
	bans, err = dao.NetworkBan().GetAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(bans) != 1 || bans[0].ASN != 64496 || bans[0].Target() != "AS64496" {
		t.Errorf("Expected only AS64496 to be banned, got %+v", bans)
	}
}
