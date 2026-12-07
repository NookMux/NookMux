SELECT "key", "at" - (("at" + 0) % 3600) AS "bucket_start" FROM "dbstore_handle_rows" WHERE "dbstore_handle_rows"."deleted_at" IS NULL
