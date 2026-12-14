-- +migrate Up

RENAME TABLE `google_images_queries` TO `image_search_queries`,
    `google_images` TO `image_search`;

UPDATE `plugins`
SET `name` = 'image_search'
WHERE `name` = 'google_images';
