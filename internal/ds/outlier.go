package ds

import (
	"time"
)

// UploadOutliers ranks the uploaders of a time window, grouped by client IP
// address, network or autonomous system, against the totals of the window.
type UploadOutliers struct {
	Groups []UploadOutlier `json:"groups"`

	// Totals across all the groups of the window, not only the listed ones.
	GroupCount          uint64  `json:"group_count"`
	Files               uint64  `json:"files"`
	Bytes               uint64  `json:"bytes"`
	BytesReadable       string  `json:"bytes_readable"`
	MedianBytes         float64 `json:"median_bytes"`
	MedianBytesReadable string  `json:"median_bytes_readable"`
	// TopTenShareOfBytes is the percentage of the bytes uploaded by the
	// ten largest groups.
	TopTenShareOfBytes float64 `json:"top_ten_share_of_bytes"`
	// CountedFrom is when the counting started, which is later than the
	// start of the window if the hourly totals do not go back that far.
	CountedFrom time.Time `json:"counted_from"`
	// UncountedFrom and UncountedTo is the time range that is left out
	// because the hourly totals are behind, or zero if none is.
	UncountedFrom time.Time `json:"uncounted_from,omitempty"`
	UncountedTo   time.Time `json:"uncounted_to,omitempty"`
}

// UploadOutlier is the uploads of one client IP address, network or
// autonomous system in a time window.
type UploadOutlier struct {
	// Key is the IP address, the network or the ASN of the group.
	Key             string `json:"key"`
	ASN             int    `json:"asn"`
	ASNOrganization string `json:"asn_organization"`
	Network         string `json:"network"`
	Country         string `json:"country"`
	Clients         uint64 `json:"clients"`
	Files           uint64 `json:"files"`
	// Bins is the sum of the bins uploaded to in each hour, so a bin
	// uploaded to in several hours is counted once for each hour.
	Bins               uint64    `json:"bins"`
	Bytes              uint64    `json:"bytes"`
	BytesReadable      string    `json:"bytes_readable"`
	ShareOfBytes       float64   `json:"share_of_bytes"`
	MedianMultiple     float64   `json:"median_multiple"`
	LastUploadAt       time.Time `json:"last_upload_at"`
	LastUploadRelative string    `json:"last_upload_relative"`
	Banned             bool      `json:"banned"`
}

// OutlierFile is a file that matches one of the abuse patterns.
type OutlierFile struct {
	BinID             string    `json:"bin_id"`
	Filename          string    `json:"filename"`
	SHA256            string    `json:"sha256"`
	Mime              string    `json:"mime"`
	Bytes             uint64    `json:"bytes"`
	BytesReadable     string    `json:"bytes_readable"`
	Downloads         uint64    `json:"downloads"`
	InStorage         bool      `json:"in_storage"`
	Blocked           bool      `json:"blocked"`
	IP                string    `json:"ip"`
	Network           string    `json:"network"`
	ASN               int       `json:"asn"`
	ASNOrganization   string    `json:"asn_organization"`
	CreatedAt         time.Time `json:"created_at"`
	CreatedAtRelative string    `json:"created_at_relative"`
}

// OutlierContent is file content that was uploaded to several bins.
type OutlierContent struct {
	SHA256             string    `json:"sha256"`
	Mime               string    `json:"mime"`
	Bytes              uint64    `json:"bytes"`
	BytesReadable      string    `json:"bytes_readable"`
	InStorage          bool      `json:"in_storage"`
	Blocked            bool      `json:"blocked"`
	Files              uint64    `json:"files"`
	Bins               uint64    `json:"bins"`
	Clients            uint64    `json:"clients"`
	Downloads          uint64    `json:"downloads"`
	ExampleFilename    string    `json:"example_filename"`
	LastUploadAt       time.Time `json:"last_upload_at"`
	LastUploadRelative string    `json:"last_upload_relative"`
}

// OutlierBin is a bin that was downloaded by many clients.
type OutlierBin struct {
	BinID                string    `json:"bin_id"`
	Downloads            uint64    `json:"downloads"`
	Clients              uint64    `json:"clients"`
	Files                uint64    `json:"files"`
	Bytes                uint64    `json:"bytes"`
	BytesReadable        string    `json:"bytes_readable"`
	LastDownloadAt       time.Time `json:"last_download_at"`
	LastDownloadRelative string    `json:"last_download_relative"`
}
