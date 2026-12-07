SELECT count(*) FROM `tokens` WHERE `user_id` = 1 AND `tokens`.`deleted_at` IS NULL
SELECT count(*) FROM `tokens` WHERE `user_id` = 1 AND `group` = 'default' AND `status` = 1 AND ((`name` LIKE 'prod!_100%' ESCAPE '!' OR `key` LIKE 'sk-snap-%' ESCAPE '!')) AND `tokens`.`deleted_at` IS NULL LIMIT 1000
SELECT * FROM `tokens` WHERE `user_id` = 1 AND `group` = 'default' AND `status` = 1 AND ((`name` LIKE 'prod!_100%' ESCAPE '!' OR `key` LIKE 'sk-snap-%' ESCAPE '!')) AND `tokens`.`deleted_at` IS NULL ORDER BY `id` DESC LIMIT 10
