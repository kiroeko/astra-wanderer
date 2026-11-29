ALTER TABLE reward_outbox ADD CONSTRAINT reward_outbox_tournament
    FOREIGN KEY (tournament_id) REFERENCES tournaments(id) ON DELETE CASCADE;
CREATE INDEX reward_outbox_tournament_idx ON reward_outbox (tournament_id) WHERE tournament_id IS NOT NULL;
