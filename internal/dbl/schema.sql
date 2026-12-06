CREATE TABLE IF NOT EXISTS bin (
	id		VARCHAR(64) NOT NULL PRIMARY KEY,
	readonly	BOOLEAN NOT NULL,
	updated_at	TIMESTAMP NOT NULL,
	created_at	TIMESTAMP NOT NULL,
	expired_at	TIMESTAMP NOT NULL,
	deleted_at	TIMESTAMP,
	approved_at	TIMESTAMP,
	downloads	BIGINT NOT NULL,
	updates		BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS file_content (
	sha256		VARCHAR(128) NOT NULL PRIMARY KEY,
	bytes		BIGINT NOT NULL,
	md5		VARCHAR(128) NOT NULL,
	sha1		VARCHAR(128) NOT NULL DEFAULT '',
	mime		VARCHAR(128) NOT NULL,
	phash		VARCHAR(16),
	in_storage	BOOLEAN NOT NULL DEFAULT false,
	blocked		BOOLEAN NOT NULL DEFAULT false,
	created_at	TIMESTAMP NOT NULL,
	last_referenced_at TIMESTAMP NOT NULL
);

CREATE TABLE IF NOT EXISTS file (
	id		BIGSERIAL NOT NULL PRIMARY KEY,
	bin_id		VARCHAR(64) NOT NULL REFERENCES bin(id) ON DELETE CASCADE,
	filename        VARCHAR(128) NOT NULL,
	sha256		VARCHAR(128) NOT NULL REFERENCES file_content(sha256) ON DELETE RESTRICT,
	downloads	BIGINT NOT NULL,
	updates 	BIGINT NOT NULL,
	ip		VARCHAR(128) NOT NULL,
	headers		TEXT NOT NULL,
	updated_at	TIMESTAMP NOT NULL,
	created_at	TIMESTAMP NOT NULL,
	deleted_at	TIMESTAMP,
	upload_duration_ms	BIGINT NOT NULL DEFAULT 0,
	UNIQUE(bin_id, filename)
);

CREATE TABLE IF NOT EXISTS transaction (
	id		BIGSERIAL NOT NULL PRIMARY KEY,
	bin_id		VARCHAR(64) NOT NULL,
	operation	TEXT NOT NULL,
	timestamp	TIMESTAMP NOT NULL,
	completed	TIMESTAMP NOT NULL,
	ip		VARCHAR(128) NOT NULL,
	method		VARCHAR(128) NOT NULL,
	path		TEXT NOT NULL,
	filename	TEXT,
	headers		TEXT NOT NULL,
	status		INT NOT NULL,
	req_bytes	BIGINT NOT NULL,
	resp_bytes	BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS client (
	ip					VARCHAR(64) NOT NULL PRIMARY KEY,
	asn					INT NOT NULL,
	asn_organization			VARCHAR(128) NOT NULL DEFAULT '',
	network					VARCHAR(64) NOT NULL,
	city					VARCHAR(64) NOT NULL,
	country					VARCHAR(64) NOT NULL,
	continent				VARCHAR(64) NOT NULL,
	proxy					BOOLEAN NOT NULL,
	requests				BIGINT NOT NULL,
	first_active_at				TIMESTAMP NOT NULL,
	last_active_at				TIMESTAMP NOT NULL,
	banned_at				TIMESTAMP,
	banned_by				VARCHAR(64) NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_bin_id ON transaction(bin_id);
CREATE INDEX IF NOT EXISTS idx_ip ON transaction(ip);
CREATE INDEX IF NOT EXISTS idx_transaction_timestamp ON transaction(timestamp);
CREATE INDEX IF NOT EXISTS idx_file_deleted_at ON file(deleted_at);
CREATE INDEX IF NOT EXISTS idx_bin_deleted_at_expired_at ON bin(expired_at, deleted_at);
CREATE INDEX IF NOT EXISTS idx_sha256 ON file(sha256);
CREATE INDEX IF NOT EXISTS idx_client_banned_at ON client(banned_at, last_active_at);
-- Partial index covering only content that is currently in storage, so it
-- stays small as history grows. Serves the lurker's pending delete scan in
-- last_referenced_at order. It replaces the plain boolean index on in_storage.
CREATE INDEX IF NOT EXISTS idx_file_content_in_storage_last_referenced ON file_content(last_referenced_at) WHERE in_storage;
DROP INDEX IF EXISTS idx_file_content_in_storage;
CREATE INDEX IF NOT EXISTS idx_file_content_blocked ON file_content(blocked) WHERE blocked = true;
CREATE INDEX IF NOT EXISTS idx_file_sha256_deleted ON file(sha256, deleted_at);
CREATE INDEX IF NOT EXISTS idx_file_active ON file(bin_id, sha256) WHERE deleted_at IS NULL;

-- Indexes for the admin top lists, recent uploads and search. Deleted files
-- and content that is no longer in storage are kept as history, so the
-- partial indexes keep the lists from reading the history. file.downloads
-- and bin.downloads are left unindexed so that the download counter updates
-- stay HOT updates.
CREATE INDEX IF NOT EXISTS idx_bin_active_updated_at ON bin(updated_at) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_bin_active_created_at ON bin(created_at) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_file_created_at ON file(created_at);
CREATE INDEX IF NOT EXISTS idx_file_active_created_at ON file(created_at) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_file_active_updated_at ON file(updated_at) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_file_active_updates ON file(updates) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_file_active_sha256 ON file(sha256) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_file_content_in_storage_sha256 ON file_content(sha256) INCLUDE (bytes) WHERE in_storage;
CREATE INDEX IF NOT EXISTS idx_file_content_in_storage_bytes ON file_content(bytes) WHERE in_storage;
CREATE INDEX IF NOT EXISTS idx_file_content_in_storage_created_at ON file_content(created_at) WHERE in_storage;

ALTER TABLE file_content ADD COLUMN IF NOT EXISTS phash VARCHAR(16);
-- sha1 is empty for content uploaded before it was calculated. It is filled in
-- the next time the same content is uploaded.
ALTER TABLE file_content ADD COLUMN IF NOT EXISTS sha1 VARCHAR(128) NOT NULL DEFAULT '';

-- Bans of whole networks. A ban covers either an address range or an
-- autonomous system, and rejects requests from every client within it.
CREATE TABLE IF NOT EXISTS network_ban (
	id		BIGSERIAL NOT NULL PRIMARY KEY,
	network		CIDR UNIQUE,
	asn		INT UNIQUE,
	banned_at	TIMESTAMP NOT NULL,
	banned_by	VARCHAR(64) NOT NULL,
	CHECK ((network IS NULL) <> (asn IS NULL))
);

-- Hourly upload totals of each client IP address, kept for the outlier
-- pages. Counting the uploads of a long time window from the file table is
-- too slow on a large table, so the lurker adds the totals of each hour
-- once it has ended. upload_stats_hour records the hours that are added.
CREATE TABLE IF NOT EXISTS upload_stats (
	hour		TIMESTAMP NOT NULL,
	ip		VARCHAR(128) NOT NULL,
	network		VARCHAR(64) NOT NULL,
	asn		INT NOT NULL,
	asn_organization VARCHAR(128) NOT NULL,
	country		VARCHAR(64) NOT NULL,
	files		BIGINT NOT NULL,
	bins		BIGINT NOT NULL,
	bytes		BIGINT NOT NULL,
	last_upload_at	TIMESTAMP NOT NULL,
	PRIMARY KEY (hour, ip)
);

CREATE TABLE IF NOT EXISTS upload_stats_hour (
	hour		TIMESTAMP NOT NULL PRIMARY KEY,
	aggregated_at	TIMESTAMP NOT NULL
);
