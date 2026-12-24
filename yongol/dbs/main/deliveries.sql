-- pending은 WebSocket 연결에 아직 보내지 않았다는 표시다. https 조회는 보지도 바꾸지도 않는다.
-- @func-managed
CREATE TABLE IF NOT EXISTS tongmun.deliveries (
    instance     TEXT NOT NULL REFERENCES tongmun.approvals (instance),
    publisher    TEXT NOT NULL,
    id           TEXT NOT NULL,
    pending      BOOLEAN NOT NULL DEFAULT true,
    delivered_at TIMESTAMPTZ, -- @nullable
    acked_at     TIMESTAMPTZ, -- @nullable
    PRIMARY KEY (instance, publisher, id),
    FOREIGN KEY (publisher, id) REFERENCES tongmun.messages (publisher, id)
);
CREATE INDEX IF NOT EXISTS deliveries_pending ON tongmun.deliveries (instance) WHERE pending;
CREATE INDEX IF NOT EXISTS deliveries_unacked ON tongmun.deliveries (instance) WHERE acked_at IS NULL;
