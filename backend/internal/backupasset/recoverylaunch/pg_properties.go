package recoverylaunch

// PGDatabaseProperties compares effective database ACLs, owner, and database
// and role-in-database settings across clusters. OIDs and ACL order are local
// to an instance. Only the digest is carried in sealed capture evidence.
const PGDatabaseProperties = `(SELECT pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(
 pg_catalog.jsonb_build_array(pg_catalog.pg_get_userbyid(d.datdba),
  (SELECT pg_catalog.jsonb_agg(priv ORDER BY priv::text COLLATE "C") FROM (
   SELECT pg_catalog.jsonb_build_array(pg_catalog.pg_get_userbyid(g.grantor),
    CASE WHEN g.grantee <> 0 THEN pg_catalog.pg_get_userbyid(g.grantee) END,
    g.privilege_type,g.is_grantable) AS priv
   FROM pg_catalog.aclexplode(COALESCE(d.datacl,pg_catalog.acldefault('d',d.datdba))) g
  ) grants),
  (SELECT pg_catalog.jsonb_agg(setting ORDER BY setting::text COLLATE "C") FROM (
   SELECT pg_catalog.jsonb_build_array(CASE WHEN s.setrole <> 0 THEN pg_catalog.pg_get_userbyid(s.setrole) END,val) AS setting
   FROM pg_catalog.pg_db_role_setting s CROSS JOIN LATERAL pg_catalog.unnest(s.setconfig) val
   WHERE s.setdatabase=d.oid
  ) settings))::text,'UTF8')),'hex')
 FROM pg_catalog.pg_database d WHERE d.datname='postgres')`
