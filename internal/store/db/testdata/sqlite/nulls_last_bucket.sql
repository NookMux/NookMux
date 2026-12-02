SELECT * FROM `dbstore_handle_rows` WHERE `dbstore_handle_rows`.`deleted_at` IS NULL ORDER BY `at` - ((`at` + 0) % 3600) IS NULL,`at` - ((`at` + 0) % 3600)
