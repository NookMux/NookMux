SELECT count(*) FROM `logs` WHERE `logs`.`model_name` LIKE "gpt-4o!_mini" ESCAPE '!' AND `logs`.`username` = "snap-owner" AND `logs`.`created_at` >= 1793160000 AND `logs`.`created_at` <= 1793163600 AND `logs`.`channel_id` = 7 AND `logs`.`group` = "default"
SELECT * FROM `logs` WHERE `logs`.`model_name` LIKE "gpt-4o!_mini" ESCAPE '!' AND `logs`.`username` = "snap-owner" AND `logs`.`created_at` >= 1793160000 AND `logs`.`created_at` <= 1793163600 AND `logs`.`channel_id` = 7 AND `logs`.`group` = "default" ORDER BY `logs`.`created_at` DESC,`logs`.`id` DESC LIMIT 20
SELECT * FROM `models` WHERE `status` = 1 AND `models`.`deleted_at` IS NULL
SELECT `id`,`icon` FROM `vendors` WHERE `id` IN (1) AND `deleted_at` IS NULL
