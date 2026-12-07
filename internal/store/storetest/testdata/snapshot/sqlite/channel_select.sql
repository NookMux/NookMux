SELECT * FROM `abilities` WHERE (`group` = "default" AND `model` = "gpt-4" AND `enabled` = true) AND `priority` = (SELECT MAX(`priority`) FROM `abilities` WHERE `group` = "default" AND `model` = "gpt-4" AND `enabled` = true) ORDER BY `weight` DESC
SELECT `id`,`type`,`setting` FROM `channels` WHERE `id` IN (1)
SELECT * FROM `channels` WHERE `channels`.`id` = 1 AND `channels`.`id` = 1 ORDER BY `channels`.`id` LIMIT 1
SELECT * FROM `abilities` WHERE ((`group` = "default" AND `model` = "gpt-4" AND `enabled` = true) AND `priority` = (SELECT MAX(`priority`) FROM `abilities` WHERE `group` = "default" AND `model` = "gpt-4" AND `enabled` = true)) AND `channel_id` != 1 ORDER BY `weight` DESC
SELECT COUNT(DISTINCT(`priority`)) FROM `abilities` WHERE `group` = "default" AND `model` = "gpt-4" AND `enabled` = true
SELECT DISTINCT(`priority`) FROM `abilities` WHERE `group` = "default" AND `model` = "gpt-4" AND `enabled` = true ORDER BY `priority` DESC
SELECT * FROM `abilities` WHERE (`group` = "default" AND `model` = "gpt-4" AND `enabled` = true) AND `priority` = 5 ORDER BY `weight` DESC
SELECT `id`,`type`,`setting` FROM `channels` WHERE `id` IN (2)
SELECT * FROM `channels` WHERE `channels`.`id` = 2 AND `channels`.`id` = 2 ORDER BY `channels`.`id` LIMIT 1
