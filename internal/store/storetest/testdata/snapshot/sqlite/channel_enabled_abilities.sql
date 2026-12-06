SELECT * FROM `abilities` WHERE `enabled` = true
SELECT abilities.*, channels.type as channel_type FROM `abilities` left join channels on abilities.channel_id = channels.id WHERE abilities.enabled = true
