-- @func-managed
CREATE TABLE IF NOT EXISTS tongmun.messages (
    publisher       TEXT NOT NULL REFERENCES tongmun.approvals (instance),
    id              TEXT NOT NULL,
    seq             BIGINT GENERATED ALWAYS AS IDENTITY UNIQUE,
    topic           TEXT NOT NULL,
    occurred_at     TEXT NOT NULL,
    subject         TEXT NOT NULL,
    payload         TEXT NOT NULL,
    accepted_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    reply_publisher TEXT, -- @nullable
    reply_id        TEXT, -- @nullable
    PRIMARY KEY (publisher, id),
    CHECK ((reply_publisher IS NULL) = (reply_id IS NULL))
);
