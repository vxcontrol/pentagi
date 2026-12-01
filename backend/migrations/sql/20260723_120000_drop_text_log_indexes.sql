-- +goose Up
-- +goose StatementBegin
DROP INDEX IF EXISTS agentlogs_task_idx;
DROP INDEX IF EXISTS vecstorelogs_query_idx;
DROP INDEX IF EXISTS searchlogs_query_idx;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE INDEX agentlogs_task_idx ON agentlogs(task);
CREATE INDEX vecstorelogs_query_idx ON vecstorelogs(query);
CREATE INDEX searchlogs_query_idx ON searchlogs(query);
-- +goose StatementEnd
