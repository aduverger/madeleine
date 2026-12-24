CREATE VIRTUAL TABLE episodes_fts USING fts5(
    l1,
    l2,
    content='episodes',
    content_rowid='rowid'
);

CREATE TRIGGER episodes_ai AFTER INSERT ON episodes BEGIN
    INSERT INTO episodes_fts(rowid, l1, l2)
    VALUES (new.rowid, new.l1, new.l2);
END;

CREATE TRIGGER episodes_ad AFTER DELETE ON episodes BEGIN
    INSERT INTO episodes_fts(episodes_fts, rowid, l1, l2)
    VALUES ('delete', old.rowid, old.l1, old.l2);
END;

CREATE TRIGGER episodes_au AFTER UPDATE OF l1, l2 ON episodes BEGIN
    INSERT INTO episodes_fts(episodes_fts, rowid, l1, l2)
    VALUES ('delete', old.rowid, old.l1, old.l2);
    INSERT INTO episodes_fts(rowid, l1, l2)
    VALUES (new.rowid, new.l1, new.l2);
END;

INSERT INTO episodes_fts(episodes_fts) VALUES('rebuild');
