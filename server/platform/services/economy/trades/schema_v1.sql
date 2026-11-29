CREATE TABLE trade_offers (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    seller_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(seller_id) = char_length(seller_id)),
    buyer_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(buyer_id) = char_length(buyer_id)),
    item_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(item_key) = char_length(item_key)),
    quantity BIGINT NOT NULL,
    price BIGINT NOT NULL,
    status VARCHAR(16) COLLATE "C" NOT NULL DEFAULT 'open' CHECK (octet_length(status) = char_length(status)),
    request_id VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(request_id) = char_length(request_id)),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT trade_seller_request UNIQUE (seller_id, request_id),
    FOREIGN KEY (seller_id) REFERENCES characters(id),
    FOREIGN KEY (buyer_id) REFERENCES characters(id),
    CHECK (status IN ('open', 'accepted', 'cancelled')),
    CHECK (quantity > 0 AND price >= 0 AND seller_id <> buyer_id)
);
CREATE INDEX trades_for_buyer ON trade_offers (buyer_id, created_at);
CREATE INDEX trades_for_seller ON trade_offers (seller_id, created_at);
