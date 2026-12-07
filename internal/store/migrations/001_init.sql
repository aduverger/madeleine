CREATE TABLE repositories (
    id TEXT PRIMARY KEY,
    created_at TEXT NOT NULL
);

CREATE TABLE repository_aliases (
    repository_id TEXT NOT NULL REFERENCES repositories(id),
    kind TEXT NOT NULL CHECK(kind IN ('common_git_dir', 'worktree_root', 'origin')),
    value TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY(kind, value)
);

CREATE TABLE conversations (
    id TEXT PRIMARY KEY,
    harness TEXT NOT NULL,
    external_id TEXT NOT NULL,
    compaction_epoch INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(harness, external_id)
);

CREATE TABLE episodes (
    id TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES conversations(id),
    harness TEXT NOT NULL,
    boundary_cursor TEXT NOT NULL,
    compaction_epoch INTEGER NOT NULL DEFAULT 0,
    summary_status TEXT NOT NULL CHECK(summary_status IN ('pending', 'published')),
    l1 TEXT,
    l2 TEXT,
    started_at TEXT NOT NULL,
    ended_at TEXT NOT NULL,
    created_at TEXT NOT NULL,
    published_at TEXT,
    UNIQUE(conversation_id, boundary_cursor)
);

CREATE TABLE episode_entries (
    id INTEGER PRIMARY KEY,
    episode_id TEXT NOT NULL REFERENCES episodes(id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK(position >= 0),
    kind TEXT NOT NULL CHECK(kind IN ('user', 'assistant', 'branch_summary', 'mutation', 'commit')),
    text TEXT NOT NULL DEFAULT '',
    meta_json TEXT NOT NULL DEFAULT '{}' CHECK(json_valid(meta_json)),
    UNIQUE(episode_id, position)
);

CREATE VIRTUAL TABLE episode_entries_fts USING fts5(
    text,
    episode_id UNINDEXED,
    position UNINDEXED,
    content='episode_entries',
    content_rowid='id'
);

CREATE TRIGGER episode_entries_ai AFTER INSERT ON episode_entries BEGIN
    INSERT INTO episode_entries_fts(rowid, text, episode_id, position)
    VALUES (new.id, new.text, new.episode_id, new.position);
END;

CREATE TRIGGER episode_entries_ad AFTER DELETE ON episode_entries BEGIN
    INSERT INTO episode_entries_fts(episode_entries_fts, rowid, text, episode_id, position)
    VALUES ('delete', old.id, old.text, old.episode_id, old.position);
END;

CREATE TRIGGER episode_entries_au AFTER UPDATE ON episode_entries BEGIN
    INSERT INTO episode_entries_fts(episode_entries_fts, rowid, text, episode_id, position)
    VALUES ('delete', old.id, old.text, old.episode_id, old.position);
    INSERT INTO episode_entries_fts(rowid, text, episode_id, position)
    VALUES (new.id, new.text, new.episode_id, new.position);
END;

CREATE TABLE episode_files (
    episode_id TEXT NOT NULL REFERENCES episodes(id) ON DELETE CASCADE,
    repository_id TEXT NOT NULL REFERENCES repositories(id),
    path TEXT NOT NULL,
    base_sha TEXT NOT NULL DEFAULT '',
    landed INTEGER NOT NULL DEFAULT 0 CHECK(landed IN (0, 1)),
    PRIMARY KEY(episode_id, repository_id, path)
);

CREATE TABLE episode_commits (
    id INTEGER PRIMARY KEY,
    repository_id TEXT NOT NULL REFERENCES repositories(id),
    episode_id TEXT NOT NULL REFERENCES episodes(id) ON DELETE CASCADE,
    original_sha TEXT NOT NULL,
    current_sha TEXT NOT NULL,
    patch_id TEXT NOT NULL DEFAULT '',
    author_email TEXT NOT NULL DEFAULT '',
    author_date TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    branch TEXT NOT NULL DEFAULT '',
    landed_sha TEXT,
    last_checked_at TEXT,
    observed_at TEXT NOT NULL,
    UNIQUE(repository_id, original_sha, episode_id)
);

CREATE INDEX repository_aliases_repo_idx
    ON repository_aliases(repository_id, kind);

CREATE INDEX episodes_pending_idx
    ON episodes(created_at, id)
    WHERE summary_status = 'pending';

CREATE INDEX episodes_conversation_idx
    ON episodes(conversation_id, ended_at DESC, id DESC);

CREATE INDEX episode_files_landed_lookup_idx
    ON episode_files(repository_id, path, episode_id)
    WHERE landed = 1;

CREATE INDEX episode_files_repo_path_idx
    ON episode_files(repository_id, path, episode_id);

CREATE INDEX episode_commits_unlanded_idx
    ON episode_commits(repository_id, last_checked_at, observed_at)
    WHERE landed_sha IS NULL;

CREATE INDEX episode_commits_current_sha_idx
    ON episode_commits(repository_id, current_sha);

CREATE INDEX episode_commits_episode_idx
    ON episode_commits(episode_id);
