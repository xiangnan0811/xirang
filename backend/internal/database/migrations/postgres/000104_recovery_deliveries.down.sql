-- Drain new writers before downgrading.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM backup_asset_recovery_deliveries) THEN
        RAISE EXCEPTION '000104 downgrade blocked: recovery delivery exists';
    END IF;
END; $$;
DROP TRIGGER trg_recovery_delivery_downgrade_admission ON schema_migrations;
DROP FUNCTION recovery_delivery_downgrade_admission();
DROP TABLE backup_asset_recovery_deliveries;
DROP FUNCTION recovery_delivery_requester_owner();
DROP FUNCTION recovery_delivery_immutable();
DROP FUNCTION recovery_delivery_no_delete();
