-- +migrate Up

DELETE
FROM `plugins`
WHERE `name` = 'google_search';
