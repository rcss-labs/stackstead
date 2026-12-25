package store

// imageUpdatesSchema holds the image update centre: what the registries last
// answered, the per-service policy, the image each service can go back to and
// the history of update runs. rollback_images keeps prev_image and file_hash so
// a tag change can be undone in the compose file too.
const imageUpdatesSchema = `CREATE TABLE image_checks (
		ref           TEXT    NOT NULL,
		platform      TEXT    NOT NULL,
		checked_at    INTEGER NOT NULL,
		remote_digest TEXT    NOT NULL DEFAULT '',
		newer_tags    TEXT    NOT NULL DEFAULT '{}',
		details       TEXT    NOT NULL DEFAULT '{}',
		error_kind    TEXT    NOT NULL DEFAULT '',
		error         TEXT    NOT NULL DEFAULT '',
		PRIMARY KEY (ref, platform)
	);
	CREATE TABLE update_policies (
		stack       TEXT NOT NULL,
		service     TEXT NOT NULL,
		policy      TEXT NOT NULL CHECK (policy IN ('off','notify','manual')),
		skip_digest TEXT NOT NULL DEFAULT '',
		skip_tag    TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (stack, service)
	);
	CREATE TABLE rollback_images (
		stack        TEXT    NOT NULL,
		service      TEXT    NOT NULL,
		image_id     TEXT    NOT NULL,
		repo_digest  TEXT    NOT NULL,
		ref          TEXT    NOT NULL,
		tag          TEXT    NOT NULL,
		created_at   INTEGER NOT NULL,
		rollback_ref TEXT    NOT NULL,
		prev_image   TEXT    NOT NULL DEFAULT '',
		file_hash    TEXT    NOT NULL DEFAULT '',
		PRIMARY KEY (stack, service)
	);
	CREATE TABLE update_runs (
		id            INTEGER PRIMARY KEY,
		op_id         TEXT    NOT NULL,
		stack         TEXT    NOT NULL,
		action        TEXT    NOT NULL,
		started_at    INTEGER NOT NULL,
		ended_at      INTEGER,
		result        TEXT    NOT NULL,
		auto_rollback INTEGER NOT NULL
	);
	CREATE TABLE update_items (
		run_id      INTEGER NOT NULL REFERENCES update_runs(id) ON DELETE CASCADE,
		service     TEXT    NOT NULL,
		from_ref    TEXT    NOT NULL,
		from_image  TEXT    NOT NULL,
		from_digest TEXT    NOT NULL,
		to_ref      TEXT    NOT NULL,
		to_image    TEXT    NOT NULL DEFAULT '',
		to_digest   TEXT    NOT NULL DEFAULT '',
		result      TEXT    NOT NULL,
		message     TEXT    NOT NULL DEFAULT ''
	);
	CREATE INDEX update_runs_stack ON update_runs(stack, started_at);
	CREATE INDEX update_items_run ON update_items(run_id);`
