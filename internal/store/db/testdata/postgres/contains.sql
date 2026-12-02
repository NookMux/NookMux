SELECT * FROM "dbstore_handle_rows" WHERE "dbstore_handle_rows"."name" LIKE $1 ESCAPE '!' AND "dbstore_handle_rows"."deleted_at" IS NULL
