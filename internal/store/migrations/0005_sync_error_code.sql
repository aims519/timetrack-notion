-- +goose Up
-- sync_error_code used in retrying blocked entries so that a row_missing error can be easily distinguished from
-- a task_not_found
ALTER TABLE entries ADD COLUMN sync_error_code TEXT NULL;
