-- +goose Up
-- +goose StatementBegin
-- btree indexes on these free-text columns (query/task) fail to insert when the
-- text exceeds the btree row-size limit of 2704 bytes (upstream #487/#482): the
-- row INSERT errors out and the log is lost. These indexes only ever serve
-- equality lookups, so a HASH index is the correct drop-in: it has no key-size
-- limit and the planner uses it automatically for `=`. Mirrors the existing
-- toolcalls_call_id_idx HASH fix (20260720).
DROP INDEX IF EXISTS agentlogs_task_idx;
CREATE INDEX agentlogs_task_idx ON agentlogs USING HASH (task);

DROP INDEX IF EXISTS vecstorelogs_query_idx;
CREATE INDEX vecstorelogs_query_idx ON vecstorelogs USING HASH (query);

DROP INDEX IF EXISTS searchlogs_query_idx;
CREATE INDEX searchlogs_query_idx ON searchlogs USING HASH (query);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS agentlogs_task_idx;
CREATE INDEX agentlogs_task_idx ON agentlogs(task);

DROP INDEX IF EXISTS vecstorelogs_query_idx;
CREATE INDEX vecstorelogs_query_idx ON vecstorelogs(query);

DROP INDEX IF EXISTS searchlogs_query_idx;
CREATE INDEX searchlogs_query_idx ON searchlogs(query);
-- +goose StatementEnd
