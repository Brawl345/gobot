-- +migrate Up

DROP TABLE IF EXISTS `brave_images`;
DROP TABLE IF EXISTS `brave_images_queries`;

DELETE
FROM `plugins`
WHERE `name` = 'brave_images';
