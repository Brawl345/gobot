-- +migrate Up

ALTER TABLE `chats`
    DROP COLUMN `gemini_history`,
    DROP COLUMN `gemini_history_expires_on`;
