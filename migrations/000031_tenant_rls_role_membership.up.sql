-- With strict row-level security, services run tenant transactions as onto_tenant_rls (SET LOCAL ROLE), which the
-- role they log in with must be allowed to do. Grants it to the role applying the migrations; when services log in
-- with another role, a database administrator grants it once: GRANT onto_tenant_rls TO <service role>;
DO $$
BEGIN
  IF NOT pg_has_role(current_user, 'onto_tenant_rls', 'SET') THEN
    EXECUTE format('GRANT onto_tenant_rls TO %I WITH SET TRUE', current_user);
  END IF;
EXCEPTION WHEN insufficient_privilege THEN
  RAISE WARNING 'role % may not grant onto_tenant_rls; a database administrator must run: GRANT onto_tenant_rls TO %;',
    current_user, quote_ident(current_user);
END $$;
