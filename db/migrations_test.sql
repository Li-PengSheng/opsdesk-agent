DO $$
BEGIN
    IF (SELECT count(*) FROM pg_tables WHERE schemaname = current_schema()) <> 5 THEN
        RAISE EXCEPTION 'expected five tables';
    END IF;
END $$;
