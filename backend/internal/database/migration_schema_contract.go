package database

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const (
	minimumRecoverySchemaVersion                    int64 = 69
	taskRunCompatibilitySchemaVersion               int64 = 72
	plainTextContentSchemaVersion                   int64 = 73
	drillDurableRecoverySchemaVersion               int64 = 74
	lifecycleEffectClaimAuditSlotSchemaVersion      int64 = 77
	taskRunCronProvenanceSchemaVersion              int64 = 82
	taskRunRecoveryCaptureSchemaVersion             int64 = 83
	alertDeliveryIntentSchemaVersion                int64 = 84
	alertDeliverySuccessSchemaVersion               int64 = 85
	taskCronOccurrenceResourceIdentitySchemaVersion int64 = 86
	backupCompletionFactsSchemaVersion              int64 = 87
	taskCronOverrideSchemaVersion                   int64 = 88
	backupFocusRetirementSchemaVersion              int64 = 90
	serviceMonitorRetirementSchemaVersion           int64 = 91
	cronBackupHealthSchemaVersion                   int64 = 92
)

const lifecycleEffectClaimAuditSlotAdmissionTrigger = "trg_recovery_point_lifecycle_effect_claim_audit_slot_downgrade_admission"
const lifecycleEffectClaimAuditSlotAdmissionFunction = "recovery_point_lifecycle_effect_claim_audit_slot_downgrade_admission"
const lifecycleEffectClaimAuditSlotClaimsTable = "recovery_point_lifecycle_effect_claims"
const lifecycleEffectClaimAuditSlotSlotsTable = "recovery_point_lifecycle_audit_slots"

const taskRunCronProvenanceTrigger = "trg_task_runs_cron_provenance_immutable"
const taskRunCronProvenanceAdmissionTrigger = "trg_task_runs_cron_provenance_downgrade_admission"
const taskRunRecoveryCaptureAdmissionTrigger = "trg_task_runs_recovery_capture_downgrade_admission"
const alertDeliveryIntentAdmissionTrigger = "trg_alert_delivery_intents_downgrade_admission"
const taskRunExecutionResourceImmutableTrigger = "trg_task_runs_execution_resource_immutable"
const taskCronOccurrenceIdentityImmutableTrigger = "trg_task_cron_occurrences_identity_immutable"
const taskCronOccurrenceResourceIdentityAdmissionTrigger = "trg_task_cron_occurrences_resource_identity_downgrade_admission"
const alertDeliverySuccessAdmissionTrigger = "trg_alert_delivery_success_downgrade_admission"
const backupRepositoryProviderKindImmutableTrigger = "trg_backup_repositories_provider_kind_immutable"
const backupCompletionDowngradeAdmissionTrigger = "trg_backup_completions_downgrade_admission"
const backupCompletionImmutableUpdateTrigger = "trg_backup_completions_immutable_update"
const backupCompletionImmutableDeleteTrigger = "trg_backup_completions_immutable_delete"
const backupCompletionImmutableTrigger = "trg_backup_completions_immutable"
const taskCronOverrideDowngradeAdmissionTrigger = "trg_task_cron_override_downgrade_admission"
const backupFocusRetirementAdmissionTrigger = "trg_backup_focus_retirement_downgrade_admission"
const backupFocusRetirementUpdateAdmissionTrigger = "trg_backup_focus_retirement_downgrade_update_admission"
const backupFocusRetirementAdmissionFunction = "backup_focus_retirement_downgrade_admission"
const serviceMonitorRetirementAdmissionTrigger = "trg_service_monitor_retirement_downgrade_admission"
const serviceMonitorRetirementUpdateAdmissionTrigger = "trg_service_monitor_retirement_downgrade_update_admission"
const serviceMonitorRetirementAdmissionFunction = "service_monitor_retirement_downgrade_admission"
const cronBackupHealthAdmissionTrigger = "trg_cron_backup_health_downgrade_admission"
const cronBackupHealthUpdateAdmissionTrigger = "trg_cron_backup_health_downgrade_update_admission"
const cronBackupHealthAdmissionFunction = "cron_backup_health_downgrade_admission"

type lifecycleEffectClaimAuditSlotTriggerContract struct {
	table                                 string
	name                                  string
	invalidReason                         string
	triggerFragments                      []string
	sqliteFragmentMinimumCounts           map[string]int
	sqliteFragments                       []string
	postgresFunctionFragmentMinimumCounts map[string]int
	postgresFunctionFragments             []string
	sqliteWhen                            string
	sqliteBody                            string
	postgresFunctionBody                  string
	postgresFunctionName                  string
}

const (
	lifecycleClaimTransitionSQLiteWhen = `
		OLD.state = 'proven'
		OR NEW.id IS NOT OLD.id
		OR NEW.attempt_id IS NOT OLD.attempt_id
		OR NEW.target_identity_digest IS NOT OLD.target_identity_digest
		OR NEW.created_at IS NOT OLD.created_at
		OR (OLD.state = 'in_flight' AND NEW.state NOT IN ('in_flight', 'uncertain', 'proven'))
		OR (OLD.state = 'uncertain' AND NEW.state NOT IN ('uncertain', 'in_flight'))
		OR (OLD.state = 'uncertain' AND NEW.state = 'uncertain')
		OR (OLD.state = 'in_flight' AND NEW.state = OLD.state
			AND (NEW.executor_id IS NOT OLD.executor_id
				OR NEW.execution_id IS NOT OLD.execution_id
				OR NEW.transition_revision IS NOT OLD.transition_revision
				OR NEW.lease_id IS NOT OLD.lease_id
				OR NEW.lease_attempt_id IS NOT OLD.lease_attempt_id
				OR NEW.lease_fence_token_hash IS NOT OLD.lease_fence_token_hash))
		OR (OLD.state = 'in_flight' AND NEW.state IN ('uncertain', 'proven')
			AND (NEW.executor_id IS NOT OLD.executor_id
				OR NEW.execution_id IS NOT OLD.execution_id
				OR NEW.transition_revision IS NOT OLD.transition_revision
				OR NEW.lease_id IS NOT OLD.lease_id
				OR NEW.lease_attempt_id IS NOT OLD.lease_attempt_id
				OR NEW.lease_fence_token_hash IS NOT OLD.lease_fence_token_hash))
		OR (OLD.state = 'uncertain' AND NEW.state = 'in_flight'
			AND NEW.execution_id IS OLD.execution_id)`
	lifecycleAuditSlotTransitionSQLiteWhen = `
		EXISTS (
			SELECT 1
			FROM recovery_point_lifecycle_audit_slots
			WHERE attempt_id = NEW.attempt_id
				AND status IN ('deleted', 'already_absent')
		)`
	lifecycleAdmissionSQLiteWhen = `
		NEW.version < 77
		AND (
			EXISTS (SELECT 1 FROM recovery_point_lifecycle_effect_claims)
			OR EXISTS (SELECT 1 FROM recovery_point_lifecycle_audit_slots)
		)`

	lifecycleClaimTransitionPostgresBody = `
		BEGIN
			IF OLD.state = 'proven' THEN
				RAISE EXCEPTION 'recovery point lifecycle effect claim is proven and immutable';
			END IF;
			IF NEW.id IS DISTINCT FROM OLD.id
			   OR NEW.attempt_id IS DISTINCT FROM OLD.attempt_id
			   OR NEW.target_identity_digest IS DISTINCT FROM OLD.target_identity_digest
			   OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
				RAISE EXCEPTION 'recovery point lifecycle effect claim identity is immutable';
			END IF;
			IF OLD.state = 'in_flight' AND NEW.state NOT IN ('in_flight', 'uncertain', 'proven') THEN
				RAISE EXCEPTION 'recovery point lifecycle effect claim state transition is invalid';
			END IF;
			IF OLD.state = 'uncertain' AND NEW.state NOT IN ('uncertain', 'in_flight') THEN
				RAISE EXCEPTION 'recovery point lifecycle effect claim takeover transition is invalid';
			END IF;
			IF OLD.state = 'uncertain' AND NEW.state = 'uncertain' THEN
				RAISE EXCEPTION 'recovery point lifecycle effect claim uncertainty is historical';
			END IF;
			IF OLD.state = 'in_flight' AND NEW.state = OLD.state
			   AND (NEW.executor_id IS DISTINCT FROM OLD.executor_id
				 OR NEW.execution_id IS DISTINCT FROM OLD.execution_id
				 OR NEW.transition_revision IS DISTINCT FROM OLD.transition_revision
				 OR NEW.lease_id IS DISTINCT FROM OLD.lease_id
				 OR NEW.lease_attempt_id IS DISTINCT FROM OLD.lease_attempt_id
				 OR NEW.lease_fence_token_hash IS DISTINCT FROM OLD.lease_fence_token_hash) THEN
				RAISE EXCEPTION 'recovery point lifecycle effect claim renewal rebinding is invalid';
			END IF;
			IF OLD.state = 'in_flight' AND NEW.state IN ('uncertain', 'proven')
			   AND (NEW.executor_id IS DISTINCT FROM OLD.executor_id
				 OR NEW.execution_id IS DISTINCT FROM OLD.execution_id
				 OR NEW.transition_revision IS DISTINCT FROM OLD.transition_revision
				 OR NEW.lease_id IS DISTINCT FROM OLD.lease_id
				 OR NEW.lease_attempt_id IS DISTINCT FROM OLD.lease_attempt_id
				 OR NEW.lease_fence_token_hash IS DISTINCT FROM OLD.lease_fence_token_hash) THEN
				RAISE EXCEPTION 'recovery point lifecycle effect claim binding changed before takeover';
			END IF;
			IF OLD.state = 'uncertain' AND NEW.state = 'in_flight'
			   AND NEW.execution_id IS NOT DISTINCT FROM OLD.execution_id THEN
				RAISE EXCEPTION 'recovery point lifecycle effect claim takeover must rotate execution_id';
			END IF;
			RETURN NEW;
		END;`
	lifecycleClaimDeletePostgresBody = `
		BEGIN
			RAISE EXCEPTION 'recovery point lifecycle effect claim is permanent';
		END;`
	lifecycleAuditSlotTransitionPostgresBody = `
		BEGIN
			PERFORM 1
			FROM recovery_point_lifecycle_attempts
			WHERE id = NEW.attempt_id
			FOR UPDATE;
			IF NOT FOUND THEN
				RAISE EXCEPTION 'recovery point lifecycle audit slot attempt is missing';
			END IF;
			IF EXISTS (
				SELECT 1
				FROM recovery_point_lifecycle_audit_slots
				WHERE attempt_id = NEW.attempt_id
				  AND status IN ('deleted', 'already_absent')
			) THEN
				RAISE EXCEPTION 'recovery point lifecycle audit slot follows a terminal status';
			END IF;
			RETURN NEW;
		END;`
	lifecycleAuditSlotImmutablePostgresBody = `
		BEGIN
			RAISE EXCEPTION 'recovery point lifecycle audit slot is immutable';
		END;`
	lifecycleAdmissionPostgresBody = `
		BEGIN
			IF NEW.version < 77 AND (
				EXISTS (SELECT 1 FROM recovery_point_lifecycle_effect_claims)
				OR EXISTS (SELECT 1 FROM recovery_point_lifecycle_audit_slots)
			) THEN
				RAISE EXCEPTION '000077 downgrade blocked: lifecycle effect claim or audit slot exists';
			END IF;
			RETURN NEW;
		END;`

	lifecycleClaimTransitionSQLiteBody     = `SELECT RAISE(ABORT, 'recovery point lifecycle effect claim transition is immutable or invalid');`
	lifecycleClaimDeleteSQLiteBody         = `SELECT RAISE(ABORT, 'recovery point lifecycle effect claim is permanent');`
	lifecycleAuditSlotTransitionSQLiteBody = `SELECT RAISE(ABORT, 'recovery point lifecycle audit slot follows a terminal status');`
	lifecycleAuditSlotImmutableSQLiteBody  = `SELECT RAISE(ABORT, 'recovery point lifecycle audit slot is immutable');`
	lifecycleAuditSlotPermanentSQLiteBody  = `SELECT RAISE(ABORT, 'recovery point lifecycle audit slot is permanent');`
	lifecycleAdmissionSQLiteBody           = `SELECT RAISE(ABORT, '000077 downgrade blocked: lifecycle effect claim or audit slot exists');`
)

// Keep the v77 guard contract declarative.  The migration is deliberately
// additive, so startup must verify not just that named objects exist, but that
// each object still carries the complete fail-closed predicate after an
// operator-side restore or table rebuild.
var lifecycleEffectClaimAuditSlotTriggerContracts = []lifecycleEffectClaimAuditSlotTriggerContract{
	{
		table:                lifecycleEffectClaimAuditSlotClaimsTable,
		name:                 "trg_recovery_point_lifecycle_effect_claims_transition",
		invalidReason:        "invalid_lifecycle_effect_claim_transition_trigger",
		triggerFragments:     []string{"before update", lifecycleEffectClaimAuditSlotClaimsTable},
		sqliteWhen:           lifecycleClaimTransitionSQLiteWhen,
		sqliteBody:           lifecycleClaimTransitionSQLiteBody,
		postgresFunctionBody: lifecycleClaimTransitionPostgresBody,
		postgresFunctionName: "recovery_point_lifecycle_effect_claim_transition_guard",
		sqliteFragmentMinimumCounts: map[string]int{
			"new.executor_id is not old.executor_id":                       2,
			"new.execution_id is not old.execution_id":                     2,
			"new.transition_revision is not old.transition_revision":       2,
			"new.lease_id is not old.lease_id":                             2,
			"new.lease_attempt_id is not old.lease_attempt_id":             2,
			"new.lease_fence_token_hash is not old.lease_fence_token_hash": 2,
		},
		sqliteFragments: []string{
			"when old.state = 'proven'",
			"new.id is not old.id",
			"new.attempt_id is not old.attempt_id",
			"new.target_identity_digest is not old.target_identity_digest",
			"new.created_at is not old.created_at",
			"old.state = 'in_flight' and new.state not in ('in_flight', 'uncertain', 'proven')",
			"old.state = 'uncertain' and new.state not in ('uncertain', 'in_flight')",
			"old.state = 'uncertain' and new.state = 'uncertain'",
			"old.state = 'in_flight' and new.state = old.state",
			"new.executor_id is not old.executor_id",
			"new.execution_id is not old.execution_id",
			"new.transition_revision is not old.transition_revision",
			"new.lease_id is not old.lease_id",
			"new.lease_attempt_id is not old.lease_attempt_id",
			"new.lease_fence_token_hash is not old.lease_fence_token_hash",
			"old.state = 'in_flight' and new.state in ('uncertain', 'proven')",
			"old.state = 'uncertain' and new.state = 'in_flight'",
			"new.execution_id is old.execution_id",
			"select raise(abort",
		},
		postgresFunctionFragmentMinimumCounts: map[string]int{
			"new.executor_id is distinct from old.executor_id":                       2,
			"new.execution_id is distinct from old.execution_id":                     2,
			"new.transition_revision is distinct from old.transition_revision":       2,
			"new.lease_id is distinct from old.lease_id":                             2,
			"new.lease_attempt_id is distinct from old.lease_attempt_id":             2,
			"new.lease_fence_token_hash is distinct from old.lease_fence_token_hash": 2,
		},
		postgresFunctionFragments: []string{
			"if old.state = 'proven' then",
			"new.id is distinct from old.id",
			"new.attempt_id is distinct from old.attempt_id",
			"new.target_identity_digest is distinct from old.target_identity_digest",
			"new.created_at is distinct from old.created_at",
			"old.state = 'in_flight' and new.state not in ('in_flight', 'uncertain', 'proven')",
			"old.state = 'uncertain' and new.state = 'uncertain'",
			"old.state = 'in_flight' and new.state = old.state",
			"new.executor_id is distinct from old.executor_id",
			"new.execution_id is distinct from old.execution_id",
			"new.transition_revision is distinct from old.transition_revision",
			"new.lease_id is distinct from old.lease_id",
			"new.lease_attempt_id is distinct from old.lease_attempt_id",
			"new.lease_fence_token_hash is distinct from old.lease_fence_token_hash",
			"old.state = 'in_flight' and new.state in ('uncertain', 'proven')",
			"old.state = 'uncertain' and new.state = 'in_flight'",
			"new.execution_id is not distinct from old.execution_id",
			"raise exception",
			"return new",
		},
	},
	{
		table:                     lifecycleEffectClaimAuditSlotClaimsTable,
		name:                      "trg_recovery_point_lifecycle_effect_claims_no_delete",
		invalidReason:             "invalid_lifecycle_effect_claim_delete_trigger",
		triggerFragments:          []string{"before delete", lifecycleEffectClaimAuditSlotClaimsTable},
		sqliteBody:                lifecycleClaimDeleteSQLiteBody,
		postgresFunctionBody:      lifecycleClaimDeletePostgresBody,
		postgresFunctionName:      "recovery_point_lifecycle_effect_claim_delete_guard",
		sqliteFragments:           []string{"select raise(abort", "permanent"},
		postgresFunctionFragments: []string{"raise exception", "permanent"},
	},
	{
		table:                lifecycleEffectClaimAuditSlotSlotsTable,
		name:                 "trg_recovery_point_lifecycle_audit_slots_transition",
		invalidReason:        "invalid_lifecycle_audit_slot_transition_trigger",
		triggerFragments:     []string{"before insert", lifecycleEffectClaimAuditSlotSlotsTable},
		sqliteWhen:           lifecycleAuditSlotTransitionSQLiteWhen,
		sqliteBody:           lifecycleAuditSlotTransitionSQLiteBody,
		postgresFunctionBody: lifecycleAuditSlotTransitionPostgresBody,
		postgresFunctionName: "recovery_point_lifecycle_audit_slot_transition_guard",
		sqliteFragments: []string{
			"when exists (",
			"from recovery_point_lifecycle_audit_slots",
			"status in ('deleted', 'already_absent')",
			"select raise(abort",
		},
		postgresFunctionFragments: []string{
			"perform 1",
			"from recovery_point_lifecycle_attempts",
			"where id = new.attempt_id",
			"for update",
			"if not found then",
			"if exists (",
			"from recovery_point_lifecycle_audit_slots",
			"status in ('deleted', 'already_absent')",
			"raise exception",
			"return new",
		},
	},
	{
		table:                     lifecycleEffectClaimAuditSlotSlotsTable,
		name:                      "trg_recovery_point_lifecycle_audit_slots_immutable_update",
		invalidReason:             "invalid_lifecycle_audit_slot_immutable_trigger",
		triggerFragments:          []string{"before update", lifecycleEffectClaimAuditSlotSlotsTable},
		sqliteBody:                lifecycleAuditSlotImmutableSQLiteBody,
		postgresFunctionBody:      lifecycleAuditSlotImmutablePostgresBody,
		postgresFunctionName:      "recovery_point_lifecycle_audit_slot_immutable_guard",
		sqliteFragments:           []string{"select raise(abort", "immutable"},
		postgresFunctionFragments: []string{"raise exception", "immutable"},
	},
	{
		table:                     lifecycleEffectClaimAuditSlotSlotsTable,
		name:                      "trg_recovery_point_lifecycle_audit_slots_immutable_delete",
		invalidReason:             "invalid_lifecycle_audit_slot_immutable_trigger",
		triggerFragments:          []string{"before delete", lifecycleEffectClaimAuditSlotSlotsTable},
		sqliteBody:                lifecycleAuditSlotPermanentSQLiteBody,
		postgresFunctionBody:      lifecycleAuditSlotImmutablePostgresBody,
		postgresFunctionName:      "recovery_point_lifecycle_audit_slot_immutable_guard",
		sqliteFragments:           []string{"select raise(abort", "permanent"},
		postgresFunctionFragments: []string{"raise exception", "immutable"},
	},
	{
		table:                "schema_migrations",
		name:                 lifecycleEffectClaimAuditSlotAdmissionTrigger,
		invalidReason:        "invalid_lifecycle_effect_claim_audit_slot_admission_trigger",
		triggerFragments:     []string{"before insert", "schema_migrations"},
		sqliteWhen:           lifecycleAdmissionSQLiteWhen,
		sqliteBody:           lifecycleAdmissionSQLiteBody,
		postgresFunctionBody: lifecycleAdmissionPostgresBody,
		postgresFunctionName: lifecycleEffectClaimAuditSlotAdmissionFunction,
		sqliteFragments: []string{
			"when new.version < 77",
			"exists (select 1 from " + lifecycleEffectClaimAuditSlotClaimsTable + ")",
			"exists (select 1 from " + lifecycleEffectClaimAuditSlotSlotsTable + ")",
			"select raise(abort",
		},
		postgresFunctionFragments: []string{
			"if new.version < 77 and (",
			"exists (select 1 from " + lifecycleEffectClaimAuditSlotClaimsTable + ")",
			"exists (select 1 from " + lifecycleEffectClaimAuditSlotSlotsTable + ")",
			"raise exception",
			"return new",
		},
	},
}

const plainTextContentAdmissionTrigger = "trg_backup_asset_plain_text_content_downgrade_admission"

const drillDurableRecoveryAdmissionTrigger = "trg_drill_durable_recovery_downgrade_admission"

var drillDurableRecoverySQLiteAdmissionFragments = []string{
	"before insert on schema_migrations",
	"when new.version < 74",
	"select 1 from task_runs",
	"where trigger_type = 'drill'",
	"and status in ('pending', 'running', 'retrying')",
	"raise(abort, '000074 downgrade blocked: active restore drill exists')",
}

var drillDurableRecoveryPostgresAdmissionTriggerFragments = []string{
	"before insert on",
	"schema_migrations",
	"execute function",
	"drill_durable_recovery_downgrade_admission()",
}

var drillDurableRecoveryPostgresAdmissionFunctionFragments = []string{
	"if new.version < 74 and exists",
	"select 1 from task_runs",
	"where trigger_type = 'drill'",
	"and status in ('pending', 'running', 'retrying')",
	"raise exception '000074 downgrade blocked: active restore drill exists'",
}
var taskRunCronProvenanceSQLiteImmutableFragments = []string{
	"before update of trigger_type, cron_scheduled_at, backup_config_fingerprint on task_runs",
	"new.trigger_type is not old.trigger_type",
	"new.cron_scheduled_at is not old.cron_scheduled_at",
	"new.backup_config_fingerprint is not old.backup_config_fingerprint",
	"coalesce(old.backup_config_fingerprint, '') = ''",
	"coalesce(new.backup_config_fingerprint, '') <> ''",
	"old.status = 'pending'",
	"select raise(abort",
}

var taskRunCronProvenanceSQLiteAdmissionFragments = []string{
	"before insert on schema_migrations",
	"when new.version < 82",
	"exists (select 1 from task_runs where cron_scheduled_at is not null)",
	"exists (select 1 from task_runs where coalesce(backup_config_fingerprint, '') <> '')",
	"select raise(abort",
}

var taskRunCronProvenancePostgresImmutableTriggerFragments = []string{
	"before update of trigger_type, cron_scheduled_at, backup_config_fingerprint on",
	"task_runs",
	"execute function",
	"task_runs_cron_provenance_immutable_guard()",
}

var taskRunCronProvenancePostgresImmutableFunctionFragments = []string{
	"if new.trigger_type is distinct from old.trigger_type",
	"new.cron_scheduled_at is distinct from old.cron_scheduled_at",
	"new.backup_config_fingerprint is distinct from old.backup_config_fingerprint",
	"coalesce(old.backup_config_fingerprint, '') = ''",
	"coalesce(new.backup_config_fingerprint, '') <> ''",
	"old.status = 'pending'",
	"raise exception",
	"return new",
}

var taskRunCronProvenancePostgresAdmissionTriggerFragments = []string{
	"before insert on",
	"schema_migrations",
	"execute function",
	"task_runs_cron_provenance_downgrade_admission()",
}

var taskRunCronProvenancePostgresAdmissionFunctionFragments = []string{
	"if new.version < 82 and (",
	"exists (select 1 from task_runs where cron_scheduled_at is not null)",
	"exists (select 1 from task_runs where coalesce(backup_config_fingerprint, '') <> '')",
	"raise exception",
	"return new",
}
var taskRunRecoveryCaptureSQLiteAdmissionFragments = []string{
	"before insert on schema_migrations",
	"when new.version < 83",
	"exists (select 1 from task_runs where coalesce(backup_capture_layout, '') <> '')",
	"exists (select 1 from task_runs where coalesce(backup_capture_root, '') <> '')",
	"exists (select 1 from task_runs where coalesce(backup_capture_manifest, '') <> '')",
	"exists (select 1 from task_runs where coalesce(backup_generation_state, '') <> '')",
	"exists (select 1 from task_runs where coalesce(backup_source_run_id, 0) <> 0)",
	"select raise(abort",
}

var taskRunRecoveryCapturePostgresAdmissionTriggerFragments = []string{
	"before insert on",
	"schema_migrations",
	"execute function",
	"task_runs_recovery_capture_downgrade_admission()",
}

var taskRunRecoveryCapturePostgresAdmissionFunctionFragments = []string{
	"if new.version < 83 and exists (",
	"select 1 from task_runs",
	"coalesce(backup_capture_layout, '') <> ''",
	"coalesce(backup_capture_root, '') <> ''",
	"coalesce(backup_capture_manifest, '') <> ''",
	"coalesce(backup_generation_state, '') <> ''",
	"coalesce(backup_source_run_id, 0) <> 0",
	"raise exception '000083 downgrade blocked: rsync recovery capture evidence exists'",
	"return new",
}

var alertDeliveryIntentSQLiteAdmissionFragments = []string{
	"before insert on schema_migrations",
	"when new.version < 84",
	"exists ( select 1 from alerts",
	"coalesce(delivery_decision, '') <> ''",
	"delivery_decided_at is not null",
	"exists ( select 1 from alert_deliveries",
	"coalesce(delivery_key, '') <> ''",
	"coalesce(attempt_id, '') <> ''",
	"lease_expires_at is not null",
	"select raise(abort",
}

var alertDeliveryIntentPostgresAdmissionTriggerFragments = []string{
	"before insert on",
	"schema_migrations",
	"execute function",
	"alert_delivery_intents_downgrade_admission()",
}

var alertDeliveryIntentPostgresAdmissionFunctionFragments = []string{
	"if new.version < 84 and (",
	"select 1 from alerts",
	"coalesce(delivery_decision, '') <> ''",
	"delivery_decided_at is not null",
	"select 1 from alert_deliveries",
	"coalesce(delivery_key, '') <> ''",
	"coalesce(attempt_id, '') <> ''",
	"lease_expires_at is not null",
	"raise exception '000084 downgrade blocked: alert delivery decision or lease evidence exists'",
	"return new",
}
var alertDeliverySuccessSQLiteAdmissionFragments = []string{
	"before insert on schema_migrations",
	"when new.version < 85",
	"exists ( select 1 from alert_deliveries",
	"sent_at is not null",
	"coalesce(decision, '') = 'unknown'",
	"select raise(abort",
}

var alertDeliverySuccessPostgresAdmissionTriggerFragments = []string{
	"before insert on",
	"schema_migrations",
	"execute function",
	"alert_delivery_success_downgrade_admission()",
}

var alertDeliverySuccessPostgresAdmissionFunctionFragments = []string{
	"if new.version < 85 and exists (",
	"select 1 from alert_deliveries",
	"sent_at is not null",
	"coalesce(decision, '') = 'unknown'",
	"raise exception '000085 downgrade blocked: alert delivery success or unknown identity evidence exists'",
	"return new",
}
var taskRunExecutionResourceSQLiteImmutableFragments = []string{
	"before update of trigger_type, executor_type_snapshot, resource_key, resource_provider, resource_node_id, resource_namespace, resource_locator, resource_evidence on task_runs",
	"coalesce(old.executor_type_snapshot, '') <> ''",
	"new.trigger_type is not old.trigger_type",
	"new.executor_type_snapshot is not old.executor_type_snapshot",
	"new.resource_key is not old.resource_key",
	"new.resource_provider is not old.resource_provider",
	"new.resource_node_id is not old.resource_node_id",
	"new.resource_namespace is not old.resource_namespace",
	"new.resource_locator is not old.resource_locator",
	"new.resource_evidence is not old.resource_evidence",
	"select raise(abort",
}

var taskRunExecutionResourcePostgresImmutableTriggerFragments = []string{
	"before update of trigger_type, executor_type_snapshot, resource_key, resource_provider, resource_node_id, resource_namespace, resource_locator, resource_evidence on",
	"task_runs",
	"execute function",
	"task_runs_execution_resource_immutable_guard()",
}

var taskRunExecutionResourcePostgresImmutableFunctionFragments = []string{
	"coalesce(old.executor_type_snapshot, '') <> ''",
	"new.trigger_type is distinct from old.trigger_type",
	"new.executor_type_snapshot is distinct from old.executor_type_snapshot",
	"new.resource_key is distinct from old.resource_key",
	"new.resource_provider is distinct from old.resource_provider",
	"new.resource_node_id is distinct from old.resource_node_id",
	"new.resource_namespace is distinct from old.resource_namespace",
	"new.resource_locator is distinct from old.resource_locator",
	"new.resource_evidence is distinct from old.resource_evidence",
	"raise exception",
	"return new",
}

var taskCronOccurrenceIdentitySQLiteFragments = []string{
	"before update of task_id, scheduled_at on task_cron_occurrences",
	"new.task_id is not old.task_id",
	"new.scheduled_at is not old.scheduled_at",
	"select raise(abort",
}

var taskCronOccurrenceIdentityPostgresTriggerFragments = []string{
	"before update of task_id, scheduled_at on",
	"task_cron_occurrences",
	"execute function",
	"task_cron_occurrences_identity_immutable_guard()",
}

var taskCronOccurrenceIdentityPostgresFunctionFragments = []string{
	"new.task_id is distinct from old.task_id",
	"new.scheduled_at is distinct from old.scheduled_at",
	"raise exception",
	"return new",
}

var taskCronOccurrenceAdmissionSQLiteFragments = []string{
	"before insert on schema_migrations",
	"when new.version < 86",
	"exists (select 1 from task_cron_occurrences)",
	"exists (select 1 from task_runs where coalesce(executor_type_snapshot, '') <> '')",
	"exists (select 1 from task_runs where coalesce(resource_key, '') <> '')",
	"exists (select 1 from task_runs where coalesce(resource_evidence, '') <> '')",
	"select raise(abort",
}

var taskCronOccurrenceAdmissionPostgresTriggerFragments = []string{
	"before insert on",
	"schema_migrations",
	"execute function",
	"task_cron_occurrences_resource_identity_downgrade_admission()",
}

var taskCronOccurrenceAdmissionPostgresFunctionFragments = []string{
	"if new.version < 86 and (",
	"exists (select 1 from task_cron_occurrences)",
	"exists (select 1 from task_runs where coalesce(executor_type_snapshot, '') <> '')",
	"exists (select 1 from task_runs where coalesce(resource_key, '') <> '')",
	"exists (select 1 from task_runs where coalesce(resource_evidence, '') <> '')",
	"raise exception",
	"return new",
}

var plainTextContentSQLiteAdmissionFragments = []string{
	"before insert on schema_migrations",
	"when new.version < 73",
	"select 1 from backup_asset_delivery_grants",
	"where renderer = 'plain_text' or profile = 'text_v2'",
	"raise(abort, '000073 downgrade blocked: plain_text/text_v2 delivery grant exists')",
}

var plainTextContentPostgresAdmissionTriggerFragments = []string{
	"before insert on",
	"schema_migrations",
	"execute function",
	"backup_asset_plain_text_content_downgrade_admission()",
}

var plainTextContentPostgresAdmissionFunctionFragments = []string{
	"if new.version < 73",
	"select 1 from backup_asset_delivery_grants",
	"where renderer = 'plain_text' or profile = 'text_v2'",
	"raise exception '000073 downgrade blocked: plain_text/text_v2 delivery grant exists'",
}

var plainTextContentSQLiteCheckFragments = []string{
	"renderer in ('escaped_text', 'plain_text'",
	"profile in ('text_v1', 'text_v2'",
	"renderer = 'plain_text' and profile = 'text_v2' and range_policy = 'none'",
	"renderer in ('escaped_text', 'plain_text', 'metadata_hex')",
}

var plainTextContentPostgresConstraintFragments = map[string][]string{
	"backup_asset_delivery_grants_renderer_check":               {"plain_text"},
	"backup_asset_delivery_grants_profile_check":                {"text_v2"},
	"backup_asset_delivery_grants_renderer_product_check":       {"renderer", "plain_text", "profile", "text_v2", "range_policy", "none"},
	"backup_asset_delivery_grants_representation_product_check": {"renderer", "plain_text", "representation_source_bytes", "source_size"},
}

const backupFocusRetirementSQLiteAdmissionWhen = "NEW.version < 90"
const backupFocusRetirementSQLiteAdmissionBody = "SELECT RAISE(ABORT, '000090 downgrade blocked: backup-focus retirement is irreversible');"
const backupFocusRetirementPostgresAdmissionBody = `
BEGIN
	IF NEW.version < 90 THEN
		RAISE EXCEPTION '000090 downgrade blocked: backup-focus retirement is irreversible';
	END IF;
	RETURN NEW;
END;`
const serviceMonitorRetirementSQLiteAdmissionWhen = "NEW.version < 91"
const serviceMonitorRetirementSQLiteAdmissionBody = "SELECT RAISE(ABORT, '000091 downgrade blocked: service-monitor retirement is irreversible');"
const serviceMonitorRetirementPostgresAdmissionBody = `
BEGIN
	IF NEW.version < 91 THEN
		RAISE EXCEPTION '000091 downgrade blocked: service-monitor retirement is irreversible';
	END IF;
	RETURN NEW;
END;`
const cronBackupHealthSQLiteAdmissionWhen = `
	NEW.version < 92
	AND (
		EXISTS (SELECT 1 FROM cron_backup_health_usage)
		OR EXISTS (SELECT 1 FROM alerts WHERE length(error_code) > 64)
	)`
const cronBackupHealthSQLiteAdmissionBody = "SELECT RAISE(ABORT, '000092 downgrade blocked: cron backup health usage or long alert code is permanent');"
const cronBackupHealthPostgresAdmissionBody = `
BEGIN
	IF NEW.version < 92 AND (
		EXISTS (SELECT 1 FROM cron_backup_health_usage)
		OR EXISTS (SELECT 1 FROM alerts WHERE length(error_code) > 64)
	) THEN
		RAISE EXCEPTION '000092 downgrade blocked: cron backup health usage or long alert code is permanent';
	END IF;
	RETURN NEW;
END;`

// ErrMigrationSchemaDrift means schema_migrations records a clean migration-69
// or newer database, but the minimum recovery schema is incomplete. The error is
// intentionally sanitized: callers can classify it with errors.Is without
// exposing SQL, DSNs, schema names, or business data.
var ErrMigrationSchemaDrift = errors.New("migration schema drift detected; startup refused")

var minimumRecoveryTables = []string{
	"backup_asset_recovery_plans",
	"backup_asset_recovery_plan_items",
	"backup_asset_recovery_preflights",
	"backup_asset_recovery_grants",
	"backup_asset_recovery_jobs",
	"backup_asset_recovery_job_items",
	"backup_asset_recovery_attempts",
	"backup_asset_recovery_checkpoints",
	"backup_asset_recovery_evidence",
	"backup_asset_recovery_result_sets",
	"backup_asset_recovery_results",
	"backup_asset_recovery_node_leases",
}

var minimumRecoveryTriggers = []struct {
	table string
	name  string
}{
	{table: "task_runs", name: "trg_backup_asset_recovery_task_runs_node_snapshot_insert"},
	{table: "task_runs", name: "trg_backup_asset_recovery_task_runs_node_snapshot_immutable"},
	{table: "schema_migrations", name: "trg_backup_asset_recovery_downgrade_admission"},
}

var taskRunCompatibilityTriggers = []struct {
	table string
	name  string
}{
	{table: "task_runs", name: "trg_backup_asset_task_runs_legacy_unknown_status_immutable"},
	{table: "schema_migrations", name: "trg_backup_asset_task_run_snapshot_compatibility_downgrade_admission"},
}

// validateMinimumRecoverySchema is read-only. It runs before any historical
// fixup and again after Up so a falsely-clean version can never authorize
// forward writes or a successful startup.
func validateMinimumRecoverySchema(db *sql.DB, dbType string, version int64) error {
	if version < minimumRecoverySchemaVersion {
		return nil
	}

	columnExists, err := migrationColumnExists(db, dbType, "task_runs", "node_id_snapshot")
	if err != nil {
		return migrationSchemaDriftError(version, "catalog_query_failed")
	}
	if !columnExists {
		return migrationSchemaDriftError(version, "missing_task_run_snapshot_column")
	}

	for _, table := range minimumRecoveryTables {
		exists, existsErr := migrationRelationExists(db, dbType, table, "table")
		if existsErr != nil {
			return migrationSchemaDriftError(version, "catalog_query_failed")
		}
		if !exists {
			return migrationSchemaDriftError(version, "missing_recovery_table")
		}
	}

	snapshotIndex, indexErr := migrationIndexContractOf(db, dbType, "task_runs", "idx_task_runs_node_snapshot_status")
	if indexErr != nil {
		if errors.Is(indexErr, sql.ErrNoRows) {
			return migrationSchemaDriftError(version, "missing_task_run_snapshot_index")
		}
		return migrationSchemaDriftError(version, "catalog_query_failed")
	}
	if !migrationIndexUsable(snapshotIndex) ||
		snapshotIndex.unique ||
		!sameMigrationIndexColumns(snapshotIndex.columns, []string{"node_id_snapshot", "status"}) ||
		strings.TrimSpace(snapshotIndex.predicate) != "" {
		return migrationSchemaDriftError(version, "invalid_task_run_snapshot_index")
	}

	for _, trigger := range minimumRecoveryTriggers {
		exists, existsErr := migrationTriggerExists(db, dbType, trigger.table, trigger.name)
		if existsErr != nil {
			return migrationSchemaDriftError(version, "catalog_query_failed")
		}
		if !exists {
			return migrationSchemaDriftError(version, "missing_recovery_trigger")
		}
		if dbType == "postgres" {
			enabled, enabledErr := migrationTriggerEnabled(db, dbType, trigger.table, trigger.name)
			if enabledErr != nil {
				return migrationSchemaDriftError(version, "catalog_query_failed")
			}
			if !enabled {
				return migrationSchemaDriftError(version, "disabled_recovery_trigger")
			}
		}
	}
	if version < taskRunCompatibilitySchemaVersion {
		return nil
	}
	for _, trigger := range taskRunCompatibilityTriggers {
		exists, existsErr := migrationTriggerExists(db, dbType, trigger.table, trigger.name)
		if existsErr != nil {
			return migrationSchemaDriftError(version, "catalog_query_failed")
		}
		if !exists {
			return migrationSchemaDriftError(version, "missing_task_run_compatibility_trigger")
		}
		if dbType == "postgres" {
			enabled, enabledErr := migrationTriggerEnabled(db, dbType, trigger.table, trigger.name)
			if enabledErr != nil {
				return migrationSchemaDriftError(version, "catalog_query_failed")
			}
			if !enabled {
				return migrationSchemaDriftError(version, "disabled_task_run_compatibility_trigger")
			}
		}
	}
	if dbType == "postgres" {
		exists, existsErr := migrationConstraintExists(db, "task_runs", "task_runs_node_id_snapshot_compatibility")
		if existsErr != nil {
			return migrationSchemaDriftError(version, "catalog_query_failed")
		}
		if !exists {
			return migrationSchemaDriftError(version, "missing_task_run_compatibility_constraint")
		}
	}
	if version < plainTextContentSchemaVersion {
		return nil
	}
	if err := validatePlainTextContentChecks(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if err := validatePlainTextContentAdmission(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < drillDurableRecoverySchemaVersion {
		return nil
	}
	if err := validateDrillDurableRecoveryColumns(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if err := validateDrillDurableRecoveryIndexes(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if err := validateDrillDurableRecoveryAdmission(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < lifecycleEffectClaimAuditSlotSchemaVersion {
		return nil
	}
	if err := validateLifecycleEffectClaimAuditSlotSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version >= 78 {
		if err := validateIdentitySecurityColumns(db, dbType, version); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}
	if version < taskRunCronProvenanceSchemaVersion {
		return nil
	}
	if err := validateTaskRunCronProvenanceSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < taskRunRecoveryCaptureSchemaVersion {
		return nil
	}
	if err := validateTaskRunRecoveryCaptureSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < alertDeliveryIntentSchemaVersion {
		return nil
	}
	if err := validateAlertDeliveryIntentSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < alertDeliverySuccessSchemaVersion {
		return nil
	}
	if err := validateAlertDeliverySuccessSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < taskCronOccurrenceResourceIdentitySchemaVersion {
		return nil
	}
	if err := validateTaskCronOccurrenceResourceIdentitySchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < backupCompletionFactsSchemaVersion {
		return nil
	}
	if err := validateBackupCompletionFactsSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < taskCronOverrideSchemaVersion {
		return nil
	}
	if err := validateTaskCronOverrideSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < backupFocusRetirementSchemaVersion {
		return nil
	}
	if err := validateBackupFocusRetirementAdmission(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < serviceMonitorRetirementSchemaVersion {
		return nil
	}
	if err := validateServiceMonitorRetirementAdmission(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < cronBackupHealthSchemaVersion {
		return nil
	}
	if err := validateCronBackupHealthSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < batchCommandRetrySchemaVersion {
		return nil
	}
	if err := validateBatchCommandRetrySchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < accountRecoverySchemaVersion {
		return nil
	}
	if err := validateAccountRecoverySchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < catalogCandidateSweepSchemaVersion {
		return nil
	}
	if err := validateCatalogCandidateSweepSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < exportRawFingerprintSchemaVersion {
		return nil
	}
	if err := validateExportRawFingerprintSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < processingSharedDerivedBlobsSchemaVersion {
		return nil
	}
	if err := validateProcessingSharedDerivedBlobsSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version < processingBackfillQuotaSchemaVersion {
		return nil
	}
	if err := validateProcessingBackfillQuotaSchema(db, dbType); err != nil {
		return migrationSchemaDriftError(version, err.Error())
	}
	if version >= 100 {
		if err := validateNodeProbeGenerationSchema(db, dbType); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}
	if version >= 101 {
		if err := validateNodeConfigRevisionSchema(db, dbType); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}
	if version >= 102 {
		if err := validateManualBackupOnlySchema(db, dbType); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}
	if version >= 103 {
		if err := validateComposedSourcesSchema(db, dbType); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}
	if version >= 104 {
		if err := validateRecoveryDeliverySchema(db, dbType); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}
	if version >= 105 {
		if err := validateGuidedTargetSchema(db, dbType); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}
	if version >= 106 {
		if err := validateRsyncNamespaceSchema(db, dbType); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}
	if version >= 107 {
		if err := validateDatabaseBackupSchema(db, dbType); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}
	if version >= 108 {
		if err := validateBackupAssetAutomationSchema(db, dbType); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}
	if version >= 109 {
		for _, column := range []string{"workspace_cleanup_reason", "workspace_cleanup_retry_at"} {
			ok, err := migrationColumnExists(db, dbType, "backup_asset_recovery_jobs", column)
			if err != nil || !ok {
				return migrationSchemaDriftError(version, "missing_"+column)
			}
		}
	}
	if version >= 110 {
		if err := validateTaskBackupSourceNodesSchema(db, dbType); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}
	if version >= 111 {
		if err := validateRecoverySplitSchema(db, dbType); err != nil {
			return migrationSchemaDriftError(version, err.Error())
		}
	}

	return nil
}

func validateLifecycleEffectClaimAuditSlotSchema(db *sql.DB, dbType string) error {
	for _, table := range []string{lifecycleEffectClaimAuditSlotClaimsTable, lifecycleEffectClaimAuditSlotSlotsTable} {
		exists, err := migrationRelationExists(db, dbType, table, "table")

		if err != nil {
			return errors.New("catalog_query_failed")
		}
		if !exists {
			return errors.New("missing_lifecycle_effect_claim_audit_slot_table")
		}
	}

	claimColumns := []struct {
		name         string
		sqliteType   string
		postgresType string
		maxLength    int64
	}{
		{name: "id", sqliteType: "text", postgresType: "character varying", maxLength: 32},
		{name: "attempt_id", sqliteType: "text", postgresType: "character varying", maxLength: 32},
		{name: "executor_id", sqliteType: "text", postgresType: "character varying", maxLength: 32},
		{name: "execution_id", sqliteType: "text", postgresType: "character varying", maxLength: 32},
		{name: "transition_revision", sqliteType: "integer", postgresType: "bigint"},
		{name: "lease_id", sqliteType: "text", postgresType: "character varying", maxLength: 32},
		{name: "lease_attempt_id", sqliteType: "text", postgresType: "character varying", maxLength: 32},
		{name: "lease_fence_token_hash", sqliteType: "text", postgresType: "character varying", maxLength: 64},
		{name: "target_identity_digest", sqliteType: "text", postgresType: "character varying", maxLength: 64},
		{name: "state", sqliteType: "text", postgresType: "character varying", maxLength: 32},
		{name: "deadline_at", sqliteType: "datetime", postgresType: "timestamp with time zone"},
		{name: "heartbeat_at", sqliteType: "datetime", postgresType: "timestamp with time zone"},
		{name: "created_at", sqliteType: "datetime", postgresType: "timestamp with time zone"},
		{name: "updated_at", sqliteType: "datetime", postgresType: "timestamp with time zone"},
	}
	if count, err := migrationColumnCount(db, dbType, lifecycleEffectClaimAuditSlotClaimsTable); err != nil {
		return errors.New("catalog_query_failed")
	} else if count != len(claimColumns) {
		return errors.New("invalid_lifecycle_effect_claim_columns")
	}
	for _, column := range claimColumns {
		if err := validateLifecycleColumn(db, dbType, lifecycleEffectClaimAuditSlotClaimsTable, column.name, column.sqliteType, column.postgresType, column.maxLength); err != nil {
			return err
		}
	}

	slotColumns := []struct {
		name         string
		sqliteType   string
		postgresType string
		maxLength    int64
	}{
		{name: "id", sqliteType: "text", postgresType: "character varying", maxLength: 32},
		{name: "attempt_id", sqliteType: "text", postgresType: "character varying", maxLength: 32},
		{name: "status", sqliteType: "text", postgresType: "character varying", maxLength: 32},
		{name: "emitted_at", sqliteType: "datetime", postgresType: "timestamp with time zone"},
		{name: "created_at", sqliteType: "datetime", postgresType: "timestamp with time zone"},
	}
	if count, err := migrationColumnCount(db, dbType, lifecycleEffectClaimAuditSlotSlotsTable); err != nil {
		return errors.New("catalog_query_failed")
	} else if count != len(slotColumns) {
		return errors.New("invalid_lifecycle_audit_slot_columns")
	}
	for _, column := range slotColumns {
		if err := validateLifecycleColumn(db, dbType, lifecycleEffectClaimAuditSlotSlotsTable, column.name, column.sqliteType, column.postgresType, column.maxLength); err != nil {
			return err
		}
	}
	for _, primaryKey := range []struct {
		table  string
		reason string
	}{
		{table: lifecycleEffectClaimAuditSlotClaimsTable, reason: "invalid_lifecycle_effect_claim_primary_key"},
		{table: lifecycleEffectClaimAuditSlotSlotsTable, reason: "invalid_lifecycle_audit_slot_primary_key"},
	} {
		columns, err := migrationPrimaryKeyColumns(db, dbType, primaryKey.table)
		if err != nil {
			return errors.New("catalog_query_failed")
		}
		if !sameMigrationIndexColumns(columns, []string{"id"}) {
			return errors.New(primaryKey.reason)
		}
	}

	for _, forbidden := range []struct {
		table  string
		column string
	}{
		{table: lifecycleEffectClaimAuditSlotClaimsTable, column: "recovery_point_id"},
		{table: lifecycleEffectClaimAuditSlotClaimsTable, column: "operation"},
		{table: lifecycleEffectClaimAuditSlotClaimsTable, column: "phase"},
		{table: lifecycleEffectClaimAuditSlotClaimsTable, column: "audit_event_id"},
		{table: lifecycleEffectClaimAuditSlotSlotsTable, column: "audit_event_id"},
	} {
		exists, err := migrationColumnExists(db, dbType, forbidden.table, forbidden.column)
		if err != nil {
			return errors.New("catalog_query_failed")
		}
		if exists {
			return errors.New("unexpected_lifecycle_effect_claim_audit_slot_column")
		}
	}

	if count, err := migrationForeignKeyCount(db, dbType, lifecycleEffectClaimAuditSlotClaimsTable); err != nil {
		return errors.New("catalog_query_failed")
	} else if count != 1 {
		return errors.New("invalid_lifecycle_effect_claim_foreign_keys")
	}
	if count, err := migrationForeignKeyCount(db, dbType, lifecycleEffectClaimAuditSlotSlotsTable); err != nil {
		return errors.New("catalog_query_failed")
	} else if count != 1 {
		return errors.New("invalid_lifecycle_audit_slot_foreign_keys")
	}
	for _, table := range []string{lifecycleEffectClaimAuditSlotClaimsTable, lifecycleEffectClaimAuditSlotSlotsTable} {
		if ok, err := migrationForeignKeyExists(db, dbType, table, "attempt_id", "recovery_point_lifecycle_attempts"); err != nil {
			return errors.New("catalog_query_failed")
		} else if !ok {
			return errors.New("missing_lifecycle_effect_claim_audit_slot_attempt_foreign_key")
		}
	}

	claimAttemptIndex, err := migrationIndexContractOf(db, dbType, lifecycleEffectClaimAuditSlotClaimsTable, "idx_recovery_point_lifecycle_effect_claims_attempt")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_lifecycle_effect_claim_attempt_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(claimAttemptIndex) ||
		!claimAttemptIndex.unique ||
		!sameMigrationIndexColumns(claimAttemptIndex.columns, []string{"attempt_id"}) ||
		strings.TrimSpace(claimAttemptIndex.predicate) != "" {
		return errors.New("invalid_lifecycle_effect_claim_attempt_index")
	}
	claimStateIndex, err := migrationIndexContractOf(db, dbType, lifecycleEffectClaimAuditSlotClaimsTable, "idx_recovery_point_lifecycle_effect_claims_state_deadline")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_lifecycle_effect_claim_state_deadline_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(claimStateIndex) ||
		claimStateIndex.unique ||
		!sameMigrationIndexColumns(claimStateIndex.columns, []string{"state", "deadline_at"}) {
		return errors.New("invalid_lifecycle_effect_claim_state_deadline_index")
	}
	slotAttemptStatusIndex, err := migrationIndexContractOf(db, dbType, lifecycleEffectClaimAuditSlotSlotsTable, "idx_recovery_point_lifecycle_audit_slots_attempt_status")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_lifecycle_audit_slot_attempt_status_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(slotAttemptStatusIndex) ||
		!slotAttemptStatusIndex.unique ||
		!sameMigrationIndexColumns(slotAttemptStatusIndex.columns, []string{"attempt_id", "status"}) ||
		strings.TrimSpace(slotAttemptStatusIndex.predicate) != "" {
		return errors.New("invalid_lifecycle_audit_slot_attempt_status_index")
	}
	slotTerminalIndex, err := migrationIndexContractOf(db, dbType, lifecycleEffectClaimAuditSlotSlotsTable, "idx_recovery_point_lifecycle_audit_slots_terminal")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_lifecycle_audit_slot_terminal_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(slotTerminalIndex) ||
		!slotTerminalIndex.unique ||
		!sameMigrationIndexColumns(slotTerminalIndex.columns, []string{"attempt_id"}) ||
		!lifecycleAuditSlotTerminalPredicateExact(dbType, slotTerminalIndex.predicate) {
		return errors.New("invalid_lifecycle_audit_slot_terminal_index")
	}
	claimChecks, err := migrationTableCheckDefinitions(db, dbType, lifecycleEffectClaimAuditSlotClaimsTable)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if err := validateLifecycleEffectClaimCheckDefinitions(dbType, claimChecks, []string{
		"id", "attempt_id", "executor_id", "execution_id", "lease_id", "lease_attempt_id",
	}, []string{"lease_fence_token_hash", "target_identity_digest"}); err != nil {
		return err
	}

	slotChecks, err := migrationTableCheckDefinitions(db, dbType, lifecycleEffectClaimAuditSlotSlotsTable)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if err := validateLifecycleAuditSlotCheckDefinitions(dbType, slotChecks); err != nil {
		return err
	}

	for _, trigger := range lifecycleEffectClaimAuditSlotTriggerContracts {
		definition, err := migrationTriggerDefinition(db, dbType, trigger.table, trigger.name)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("missing_lifecycle_effect_claim_audit_slot_trigger")
			}
			return errors.New("catalog_query_failed")
		}
		if dbType == "postgres" {
			enabled, enabledErr := migrationTriggerEnabled(db, dbType, trigger.table, trigger.name)
			if enabledErr != nil {
				return errors.New("catalog_query_failed")
			}
			if !enabled {
				return errors.New(trigger.invalidReason)
			}
		}
		normalizedTrigger := normalizeMigrationDefinition(definition)
		if !containsMigrationFragments(normalizedTrigger, trigger.triggerFragments) {
			return errors.New(trigger.invalidReason)
		}
		if dbType == "sqlite" {
			if !containsMigrationFragments(normalizedTrigger, trigger.sqliteFragments) ||
				!containsMigrationFragmentCounts(normalizedTrigger, trigger.sqliteFragmentMinimumCounts) ||
				!lifecycleSQLiteGuardDefinitionExact(definition, trigger) {
				return errors.New(trigger.invalidReason)
			}
			continue
		}
		if !lifecyclePostgresGuardDefinitionExact(definition, trigger) ||
			!containsMigrationFragments(normalizedTrigger, []string{"for each row", "execute function", migrationCatalogIdentifier("postgres", trigger.postgresFunctionName) + "()"}) {
			return errors.New(trigger.invalidReason)
		}
		functionDefinition, functionErr := migrationTriggerFunctionDefinition(db, trigger.table, trigger.name)
		if functionErr != nil {
			return errors.New("catalog_query_failed")
		}
		normalizedFunction := normalizeMigrationDefinition(functionDefinition)
		if !containsMigrationFragments(normalizedFunction, []string{"returns trigger", "language plpgsql"}) ||
			!containsMigrationFragments(normalizedFunction, trigger.postgresFunctionFragments) ||
			!containsMigrationFragmentCounts(normalizedFunction, trigger.postgresFunctionFragmentMinimumCounts) ||
			!lifecyclePostgresGuardFunctionDefinitionExact(functionDefinition, trigger) {
			return errors.New(trigger.invalidReason)
		}
	}
	for _, trigger := range []struct {
		table string
		name  string
	}{
		{table: "schema_migrations", name: "trg_backup_asset_lifecycle_downgrade_admission"},
		{table: "schema_migrations", name: "trg_backup_asset_ga_downgrade_admission"},
		{table: "schema_migrations", name: "trg_backup_asset_task_run_snapshot_compatibility_downgrade_admission"},
		{table: "schema_migrations", name: plainTextContentAdmissionTrigger},
		{table: "schema_migrations", name: drillDurableRecoveryAdmissionTrigger},
		{table: "schema_migrations", name: "trg_rclone_native_version_evidence_downgrade_admission"},
		{table: "schema_migrations", name: "trg_provider_native_version_reference_reason_downgrade_admission"},
	} {
		definition, err := migrationTriggerDefinition(db, dbType, trigger.table, trigger.name)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("missing_lifecycle_effect_claim_audit_slot_trigger")
			}
			return errors.New("catalog_query_failed")
		}
		if dbType == "postgres" {
			enabled, enabledErr := migrationTriggerEnabled(db, dbType, trigger.table, trigger.name)
			if enabledErr != nil {
				return errors.New("catalog_query_failed")
			}
			if !enabled {
				return errors.New("invalid_lifecycle_effect_claim_audit_slot_trigger")
			}
		}
		normalized := normalizeMigrationDefinition(definition)
		if !containsMigrationFragments(normalized, []string{"before insert", "schema_migrations"}) {
			return errors.New("invalid_lifecycle_effect_claim_audit_slot_trigger")
		}
		if dbType == "postgres" {
			functionDefinition, functionErr := migrationTriggerFunctionDefinition(db, trigger.table, trigger.name)
			if functionErr != nil {
				return errors.New("catalog_query_failed")
			}
			normalizedFunction := normalizeMigrationDefinition(functionDefinition)
			if trigger.name == "trg_provider_native_version_reference_reason_downgrade_admission" {
				if !containsMigrationFragments(normalizedFunction, []string{"new.version < 76", "provider_native_version_referenced", "return new"}) {
					return errors.New("invalid_provider_native_version_reference_reason_admission_trigger")
				}
			} else if !strings.Contains(normalizedFunction, "return new") {
				return errors.New("invalid_lifecycle_effect_claim_audit_slot_trigger")
			}
		}
	}
	return nil
}
func validateTaskCronOccurrenceResourceIdentitySchema(db *sql.DB, dbType string) error {
	if exists, err := migrationRelationExists(db, dbType, "task_cron_occurrences", "table"); err != nil {
		return errors.New("catalog_query_failed")
	} else if !exists {
		return errors.New("missing_task_cron_occurrences_table")
	}
	if count, err := migrationColumnCount(db, dbType, "task_cron_occurrences"); err != nil {
		return errors.New("catalog_query_failed")
	} else if count != 10 {
		return errors.New("invalid_task_cron_occurrences_column_count")
	}

	type columnContract struct {
		table        string
		name         string
		sqliteType   string
		postgresType string
		maxLength    int64
		notNull      bool
		defaultSQL   string
	}
	columns := []columnContract{
		{table: "task_runs", name: "executor_type_snapshot", sqliteType: "varchar(32)", postgresType: "character varying", maxLength: 32, notNull: true, defaultSQL: "''"},
		{table: "task_runs", name: "resource_key", sqliteType: "varchar(64)", postgresType: "character varying", maxLength: 64, notNull: true, defaultSQL: "''"},
		{table: "task_runs", name: "resource_provider", sqliteType: "varchar(32)", postgresType: "character varying", maxLength: 32, notNull: true, defaultSQL: "''"},
		{table: "task_runs", name: "resource_node_id", sqliteType: "integer", postgresType: "bigint", notNull: true, defaultSQL: "0"},
		{table: "task_runs", name: "resource_namespace", sqliteType: "varchar(255)", postgresType: "character varying", maxLength: 255, notNull: true, defaultSQL: "''"},
		{table: "task_runs", name: "resource_locator", sqliteType: "varchar(512)", postgresType: "character varying", maxLength: 512, notNull: true, defaultSQL: "''"},
		{table: "task_runs", name: "resource_evidence", sqliteType: "text", postgresType: "text", notNull: true, defaultSQL: "''"},
		{table: "task_cron_occurrences", name: "task_id", sqliteType: "integer", postgresType: "bigint", notNull: true},
		{table: "task_cron_occurrences", name: "scheduled_at", sqliteType: "datetime", postgresType: "timestamp with time zone", notNull: true},
		{table: "task_cron_occurrences", name: "state", sqliteType: "varchar(16)", postgresType: "character varying", maxLength: 16, notNull: true, defaultSQL: "'queued'"},
		{table: "task_cron_occurrences", name: "task_run_id", sqliteType: "integer", postgresType: "bigint"},
		{table: "task_cron_occurrences", name: "dispatch_owner_id", sqliteType: "varchar(64)", postgresType: "character varying", maxLength: 64, notNull: true, defaultSQL: "''"},
		{table: "task_cron_occurrences", name: "dispatch_lease_until", sqliteType: "datetime", postgresType: "timestamp with time zone"},
		{table: "task_cron_occurrences", name: "reason", sqliteType: "text", postgresType: "text", notNull: true, defaultSQL: "''"},
		{table: "task_cron_occurrences", name: "created_at", sqliteType: "datetime", postgresType: "timestamp with time zone", notNull: true},
		{table: "task_cron_occurrences", name: "updated_at", sqliteType: "datetime", postgresType: "timestamp with time zone", notNull: true},
	}
	for _, expected := range columns {
		contract, err := migrationColumnContractOf(db, dbType, expected.table, expected.name)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("missing_task_cron_occurrences_column")
			}
			return errors.New("catalog_query_failed")
		}
		wantType := expected.sqliteType
		if dbType == "postgres" {
			wantType = expected.postgresType
			if expected.maxLength > 0 && contract.maxLength != expected.maxLength {
				return errors.New("invalid_task_cron_occurrences_column")
			}
		}
		if contract.dataType != wantType || contract.notNull != expected.notNull {
			return errors.New("invalid_task_cron_occurrences_column")
		}
		if expected.defaultSQL != "" {
			gotDefault := normalizeMigrationSQLToken(contract.defaultSQL)
			wantDefault := normalizeMigrationSQLToken(expected.defaultSQL)
			if dbType == "postgres" && strings.HasPrefix(expected.defaultSQL, "'") {
				if expected.postgresType == "text" {
					wantDefault = normalizeMigrationSQLToken(expected.defaultSQL + "::text")
				} else {
					wantDefault = normalizeMigrationSQLToken(expected.defaultSQL + "::charactervarying")
				}
			}
			if gotDefault != wantDefault {
				return errors.New("invalid_task_cron_occurrences_column")
			}
		}
	}

	uniqueOccurrence, err := migrationIndexContractOf(db, dbType, "task_cron_occurrences", "idx_task_cron_occurrences_task_scheduled")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_task_cron_occurrence_identity_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(uniqueOccurrence) || !uniqueOccurrence.unique ||
		!sameMigrationIndexColumns(uniqueOccurrence.columns, []string{"task_id", "scheduled_at"}) ||
		strings.TrimSpace(uniqueOccurrence.predicate) != "" {
		return errors.New("invalid_task_cron_occurrence_identity_index")
	}
	queueIndex, err := migrationIndexContractOf(db, dbType, "task_cron_occurrences", "idx_task_cron_occurrences_queue")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_task_cron_occurrence_queue_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(queueIndex) || queueIndex.unique ||
		!sameMigrationIndexColumns(queueIndex.columns, []string{"state", "scheduled_at", "id"}) ||
		strings.TrimSpace(queueIndex.predicate) != "" {
		return errors.New("invalid_task_cron_occurrence_queue_index")
	}
	taskRunIndex, err := migrationIndexContractOf(db, dbType, "task_cron_occurrences", "idx_task_cron_occurrences_task_run")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_task_cron_occurrence_task_run_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(taskRunIndex) || !taskRunIndex.unique ||
		!sameMigrationIndexColumns(taskRunIndex.columns, []string{"task_run_id"}) ||
		normalizeMigrationPredicate(taskRunIndex.predicate) != "task_run_idisnotnull" {
		return errors.New("invalid_task_cron_occurrence_task_run_index")
	}
	resourceIndex, err := migrationIndexContractOf(db, dbType, "task_runs", "idx_task_runs_resource_hold")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_task_run_resource_hold_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(resourceIndex) || resourceIndex.unique ||
		!sameMigrationIndexColumns(resourceIndex.columns, []string{"resource_key", "backup_generation_state", "status"}) ||
		strings.TrimSpace(resourceIndex.predicate) != "" {
		return errors.New("invalid_task_run_resource_hold_index")
	}
	activeResourceIndex, err := migrationIndexContractOf(db, dbType, "task_runs", "idx_task_runs_resource_active_unique")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_task_run_resource_active_unique_index")
		}
		return errors.New("catalog_query_failed")
	}
	activeResourcePredicate := normalizeMigrationPredicate(activeResourceIndex.predicate)
	activeResourcePredicateValid := (dbType == "sqlite" &&
		activeResourcePredicate == "resource_key<>''andbackup_generation_statein'writing','unknown'") ||
		(dbType == "postgres" &&
			activeResourcePredicate == "resource_key<>''andbackup_generation_state=anyarray['writing','unknown']")
	if !migrationIndexUsable(activeResourceIndex) || !activeResourceIndex.unique ||
		!sameMigrationIndexColumns(activeResourceIndex.columns, []string{"resource_key"}) ||
		!activeResourcePredicateValid {
		return errors.New("invalid_task_run_resource_active_unique_index")
	}
	executorIndex, err := migrationIndexContractOf(db, dbType, "task_runs", "idx_task_runs_executor_snapshot")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_task_run_executor_snapshot_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(executorIndex) || executorIndex.unique ||
		!sameMigrationIndexColumns(executorIndex.columns, []string{"executor_type_snapshot", "node_id_snapshot", "status"}) ||
		strings.TrimSpace(executorIndex.predicate) != "" {
		return errors.New("invalid_task_run_executor_snapshot_index")
	}

	checkTrigger := func(table, name string, sqliteFragments, postgresTriggerFragments, postgresFunctionFragments []string) error {
		definition, err := migrationTriggerDefinition(db, dbType, table, name)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("missing_task_cron_occurrence_trigger")
			}
			return errors.New("catalog_query_failed")
		}
		if dbType == "postgres" {
			enabled, enabledErr := migrationTriggerEnabled(db, dbType, table, name)
			if enabledErr != nil {
				return errors.New("catalog_query_failed")
			}
			if !enabled {
				return errors.New("disabled_task_cron_occurrence_trigger")
			}
			if !containsMigrationFragments(normalizeMigrationDefinition(definition), postgresTriggerFragments) {
				return errors.New("invalid_task_cron_occurrence_trigger")
			}
			functionDefinition, functionErr := migrationTriggerFunctionDefinition(db, table, name)
			if functionErr != nil {
				if errors.Is(functionErr, sql.ErrNoRows) {
					return errors.New("invalid_task_cron_occurrence_trigger")
				}
				return errors.New("catalog_query_failed")
			}
			if !containsMigrationFragments(normalizeMigrationDefinition(functionDefinition), postgresFunctionFragments) {
				return errors.New("invalid_task_cron_occurrence_trigger")
			}
			return nil
		}
		if !containsMigrationFragments(normalizeMigrationDefinition(definition), sqliteFragments) {
			return errors.New("invalid_task_cron_occurrence_trigger")
		}
		return nil
	}
	if err := checkTrigger("task_runs", taskRunExecutionResourceImmutableTrigger,
		taskRunExecutionResourceSQLiteImmutableFragments,
		taskRunExecutionResourcePostgresImmutableTriggerFragments,
		taskRunExecutionResourcePostgresImmutableFunctionFragments); err != nil {
		return err
	}
	if err := checkTrigger("task_cron_occurrences", taskCronOccurrenceIdentityImmutableTrigger,
		taskCronOccurrenceIdentitySQLiteFragments,
		taskCronOccurrenceIdentityPostgresTriggerFragments,
		taskCronOccurrenceIdentityPostgresFunctionFragments); err != nil {
		return err
	}
	if err := checkTrigger("schema_migrations", taskCronOccurrenceResourceIdentityAdmissionTrigger,
		taskCronOccurrenceAdmissionSQLiteFragments,
		taskCronOccurrenceAdmissionPostgresTriggerFragments,
		taskCronOccurrenceAdmissionPostgresFunctionFragments); err != nil {
		return err
	}
	return nil
}

func validateBackupCompletionFactsSchema(db *sql.DB, dbType string) error {
	const table = "backup_completions"
	exists, err := migrationRelationExists(db, dbType, table, "table")
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if !exists {
		return errors.New("missing_backup_completion_facts_table")
	}
	count, err := migrationColumnCount(db, dbType, table)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if count != 11 {
		return errors.New("invalid_backup_completion_facts_column_count")
	}

	primaryKey, err := migrationPrimaryKeyColumns(db, dbType, table)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if !sameMigrationIndexColumns(primaryKey, []string{"id"}) {
		return errors.New("invalid_backup_completion_facts_primary_key")
	}

	type columnContract struct {
		name            string
		sqliteType      string
		postgresType    string
		maxLength       int64
		sqliteNotNull   bool
		postgresNotNull bool
		defaultSQL      string
	}
	columns := []columnContract{
		{name: "id", sqliteType: "integer", postgresType: "bigint", postgresNotNull: true},
		{name: "task_id", sqliteType: "integer", postgresType: "bigint"},
		{name: "task_run_id", sqliteType: "integer", postgresType: "bigint"},
		{name: "node_id", sqliteType: "integer", postgresType: "bigint", sqliteNotNull: true, postgresNotNull: true},
		{name: "executor_type", sqliteType: "text", postgresType: "character varying", maxLength: 32, sqliteNotNull: true, postgresNotNull: true, defaultSQL: "''"},
		{name: "fact_kind", sqliteType: "text", postgresType: "character varying", maxLength: 32, sqliteNotNull: true, postgresNotNull: true},
		{name: "evidence_status", sqliteType: "text", postgresType: "character varying", maxLength: 16, sqliteNotNull: true, postgresNotNull: true},
		{name: "completed_at", sqliteType: "datetime", postgresType: "timestamp with time zone", sqliteNotNull: true, postgresNotNull: true},
		{name: "evidence_ref", sqliteType: "text", postgresType: "character varying", maxLength: 64, sqliteNotNull: true, postgresNotNull: true, defaultSQL: "''"},
		{name: "created_at", sqliteType: "datetime", postgresType: "timestamp with time zone", sqliteNotNull: true, postgresNotNull: true},
		{name: "updated_at", sqliteType: "datetime", postgresType: "timestamp with time zone", sqliteNotNull: true, postgresNotNull: true},
	}
	for _, expected := range columns {
		contract, err := migrationColumnContractOf(db, dbType, table, expected.name)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("missing_backup_completion_facts_column")
			}
			return errors.New("catalog_query_failed")
		}
		wantType := expected.sqliteType
		wantNotNull := expected.sqliteNotNull
		if dbType == "postgres" {
			wantType = expected.postgresType
			wantNotNull = expected.postgresNotNull
			if expected.maxLength > 0 && contract.maxLength != expected.maxLength {
				return errors.New("invalid_backup_completion_facts_column")
			}
		}
		if contract.dataType != wantType || contract.notNull != wantNotNull {
			return errors.New("invalid_backup_completion_facts_column")
		}
		if expected.defaultSQL != "" {
			gotDefault := normalizeMigrationSQLToken(contract.defaultSQL)
			wantDefault := normalizeMigrationSQLToken(expected.defaultSQL)
			if dbType == "postgres" {
				wantDefault = normalizeMigrationSQLToken(expected.defaultSQL + "::charactervarying")
			}
			if gotDefault != wantDefault {
				return errors.New("invalid_backup_completion_facts_column")
			}
		}
	}

	taskRunIndex, err := migrationIndexContractOf(db, dbType, table, "idx_backup_completions_task_run")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_backup_completion_task_run_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(taskRunIndex) || !taskRunIndex.unique ||
		!sameMigrationIndexColumns(taskRunIndex.columns, []string{"task_run_id"}) ||
		strings.TrimSpace(taskRunIndex.predicate) != "" {
		return errors.New("invalid_backup_completion_task_run_index")
	}

	nodeCompletedIndex, err := migrationIndexContractOf(db, dbType, table, "idx_backup_completions_node_completed")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_backup_completion_node_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(nodeCompletedIndex) || nodeCompletedIndex.unique ||
		!sameMigrationIndexColumns(nodeCompletedIndex.columns, []string{"node_id", "completed_at", "id"}) ||
		strings.TrimSpace(nodeCompletedIndex.predicate) != "" {
		return errors.New("invalid_backup_completion_node_index")
	}

	verifiedIndex, err := migrationIndexContractOf(db, dbType, table, "idx_backup_completions_verified_task")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_backup_completion_verified_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(verifiedIndex) || verifiedIndex.unique ||
		!sameMigrationIndexColumns(verifiedIndex.columns, []string{"task_id", "completed_at", "id"}) ||
		normalizeMigrationPredicate(verifiedIndex.predicate) != "evidence_status='verified'" {
		return errors.New("invalid_backup_completion_verified_index")
	}

	unverifiedIndex, err := migrationIndexContractOf(db, dbType, table, "idx_backup_completions_unverified_ref")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_backup_completion_unverified_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(unverifiedIndex) || !unverifiedIndex.unique ||
		!sameMigrationIndexColumns(unverifiedIndex.columns, []string{"evidence_ref"}) ||
		normalizeMigrationPredicate(unverifiedIndex.predicate) != "evidence_status='unverified'andevidence_ref<>''" {
		return errors.New("invalid_backup_completion_unverified_index")
	}

	checkFragments := []string{
		"node_id > 0 OR (fact_kind = 'legacy_unverified' AND node_id = 0)",
		"task_id IS NULL",
		"task_run_id IS NULL",
		"executor_type IN ('', 'rsync', 'restic', 'rclone')",
		"fact_kind IN ('legacy_transfer_completed', 'managed_committed', 'legacy_unverified')",
		"evidence_status IN ('verified', 'unverified')",
		"fact_kind = 'legacy_unverified'",
		"fact_kind = 'legacy_transfer_completed'",
		"fact_kind = 'managed_committed'",
	}
	if dbType == "sqlite" {
		var definition string
		if err := db.QueryRow("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&definition); err != nil {
			return errors.New("catalog_query_failed")
		}
		if !containsMigrationFragments(normalizeMigrationDefinition(definition), checkFragments) {
			return errors.New("invalid_backup_completion_facts_checks")
		}
	} else {
		constraintFragments := []struct {
			name      string
			fragments []string
		}{
			{name: "backup_completions_node_positive", fragments: []string{"node_id > 0", "legacy_unverified", "node_id = 0"}},
			{name: "backup_completions_task_positive", fragments: []string{"task_id IS NULL", "task_id > 0"}},
			{name: "backup_completions_run_positive", fragments: []string{"task_run_id IS NULL", "task_run_id > 0"}},
			{name: "backup_completions_executor_valid", fragments: []string{"executor_type", "rsync", "restic", "rclone"}},
			{name: "backup_completions_kind_valid", fragments: []string{"fact_kind", "legacy_transfer_completed", "managed_committed", "legacy_unverified"}},
			{name: "backup_completions_evidence_valid", fragments: []string{"evidence_status", "verified", "unverified"}},
			{name: "backup_completions_shape_valid", fragments: []string{"legacy_unverified", "legacy_transfer_completed", "managed_committed", "evidence_ref"}},
		}
		for _, expected := range constraintFragments {
			exists, err := migrationConstraintExists(db, table, expected.name)
			if err != nil {
				return errors.New("catalog_query_failed")
			}
			if !exists {
				return errors.New("missing_backup_completion_facts_constraint")
			}
			definition, err := migrationConstraintDefinition(db, table, expected.name)
			if err != nil {
				return errors.New("catalog_query_failed")
			}
			if !containsMigrationFragments(normalizeMigrationDefinition(definition), expected.fragments) {
				return errors.New("invalid_backup_completion_facts_checks")
			}
		}
	}

	checkTrigger := func(table, name string, sqliteFragments, postgresTriggerFragments, postgresFunctionFragments []string) error {
		definition, err := migrationTriggerDefinition(db, dbType, table, name)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("missing_backup_completion_facts_trigger")
			}
			return errors.New("catalog_query_failed")
		}
		normalized := normalizeMigrationDefinition(definition)
		if dbType == "sqlite" {
			if !containsMigrationFragments(normalized, sqliteFragments) {
				return errors.New("invalid_backup_completion_facts_trigger")
			}
			return nil
		}
		enabled, err := migrationTriggerEnabled(db, dbType, table, name)
		if err != nil {
			return errors.New("catalog_query_failed")
		}
		if !enabled || !containsMigrationFragments(normalized, postgresTriggerFragments) {
			return errors.New("invalid_backup_completion_facts_trigger")
		}
		functionDefinition, err := migrationTriggerFunctionDefinition(db, table, name)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("invalid_backup_completion_facts_trigger")
			}
			return errors.New("catalog_query_failed")
		}
		if !containsMigrationFragments(normalizeMigrationDefinition(functionDefinition), postgresFunctionFragments) {
			return errors.New("invalid_backup_completion_facts_trigger")
		}
		return nil
	}
	if err := checkTrigger("backup_repositories", backupRepositoryProviderKindImmutableTrigger,
		[]string{"before update of provider_kind on backup_repositories", "select raise(abort", "000087 backup repository provider kind is immutable"},
		[]string{"before update of provider_kind on", "backup_repositories", "execute function backup_repositories_provider_kind_immutable_guard()"},
		[]string{"returns trigger", "raise exception '000087 backup repository provider kind is immutable'"}); err != nil {
		return err
	}
	if dbType == "sqlite" {
		if err := checkTrigger(table, backupCompletionImmutableUpdateTrigger,
			[]string{"before update on backup_completions", "select raise(abort", "000087 backup completion facts are immutable"}, nil, nil); err != nil {
			return err
		}
		if err := checkTrigger(table, backupCompletionImmutableDeleteTrigger,
			[]string{"before delete on backup_completions", "select raise(abort", "000087 backup completion facts are immutable"}, nil, nil); err != nil {
			return err
		}
		if err := checkTrigger("schema_migrations", backupCompletionDowngradeAdmissionTrigger,
			[]string{"before insert on schema_migrations", "new.version < 87", "exists (select 1 from backup_completions)", "select raise(abort", "000087 downgrade blocked: backup completion evidence exists"}, nil, nil); err != nil {
			return err
		}
	} else {
		if err := checkTrigger(table, backupCompletionImmutableTrigger, nil,
			[]string{"before delete or update on", "backup_completions", "execute function backup_completions_immutable_guard()"},
			[]string{"returns trigger", "raise exception '000087 backup completion facts are immutable'"}); err != nil {
			return err
		}
		if err := checkTrigger("schema_migrations", backupCompletionDowngradeAdmissionTrigger, nil,
			[]string{"before insert on", "schema_migrations", "execute function backup_completions_downgrade_admission()"},
			[]string{"returns trigger", "if new.version < 87 and exists (select 1 from backup_completions)", "raise exception '000087 downgrade blocked: backup completion evidence exists'", "return new"}); err != nil {
			return err
		}
	}
	return nil
}

func validateTaskRunCronProvenanceSchema(db *sql.DB, dbType string) error {
	for _, column := range []string{"cron_scheduled_at", "backup_config_fingerprint"} {
		exists, err := migrationColumnExists(db, dbType, "task_runs", column)
		if err != nil {
			return errors.New("catalog_query_failed")
		}
		if !exists {
			return errors.New("missing_task_run_cron_provenance_column")
		}
	}

	index, err := migrationIndexContractOf(db, dbType, "task_runs", "idx_task_runs_cron_occurrence")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_task_run_cron_occurrence_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(index) || !index.unique ||
		!sameMigrationIndexColumns(index.columns, []string{"task_id", "cron_scheduled_at"}) {
		return errors.New("invalid_task_run_cron_occurrence_index")
	}
	predicate := normalizeMigrationPredicate(index.predicate)
	if predicate != "trigger_type='cron'andcron_scheduled_atisnotnull" {
		return errors.New("invalid_task_run_cron_occurrence_index")
	}

	for _, trigger := range []struct {
		table string
		name  string
	}{
		{table: "task_runs", name: taskRunCronProvenanceTrigger},
		{table: "schema_migrations", name: taskRunCronProvenanceAdmissionTrigger},
	} {
		definition, triggerErr := migrationTriggerDefinition(db, dbType, trigger.table, trigger.name)
		if triggerErr != nil {
			if errors.Is(triggerErr, sql.ErrNoRows) {
				return errors.New("missing_task_run_cron_provenance_trigger")
			}
			return errors.New("catalog_query_failed")
		}
		if dbType == "postgres" {
			enabled, enabledErr := migrationTriggerEnabled(db, dbType, trigger.table, trigger.name)
			if enabledErr != nil {
				return errors.New("catalog_query_failed")
			}
			if !enabled {
				return errors.New("disabled_task_run_cron_provenance_trigger")
			}
		}

		var triggerFragments []string
		var functionFragments []string
		if trigger.name == taskRunCronProvenanceTrigger {
			if dbType == "postgres" {
				triggerFragments = taskRunCronProvenancePostgresImmutableTriggerFragments
				functionFragments = taskRunCronProvenancePostgresImmutableFunctionFragments
			} else {
				triggerFragments = taskRunCronProvenanceSQLiteImmutableFragments
			}
		} else if dbType == "postgres" {
			triggerFragments = taskRunCronProvenancePostgresAdmissionTriggerFragments
			functionFragments = taskRunCronProvenancePostgresAdmissionFunctionFragments
		} else {
			triggerFragments = taskRunCronProvenanceSQLiteAdmissionFragments
		}
		if !containsMigrationFragments(normalizeMigrationDefinition(definition), triggerFragments) {
			return errors.New("invalid_task_run_cron_provenance_trigger")
		}
		if dbType != "postgres" {
			continue
		}
		functionDefinition, functionErr := migrationTriggerFunctionDefinition(db, trigger.table, trigger.name)
		if functionErr != nil {
			if errors.Is(functionErr, sql.ErrNoRows) {
				return errors.New("invalid_task_run_cron_provenance_trigger")
			}
			return errors.New("catalog_query_failed")
		}
		if !containsMigrationFragments(normalizeMigrationDefinition(functionDefinition), functionFragments) {
			return errors.New("invalid_task_run_cron_provenance_trigger")
		}
	}
	return nil
}

func containsMigrationFragments(normalized string, fragments []string) bool {
	for _, fragment := range fragments {
		if !strings.Contains(normalized, normalizeMigrationDefinition(fragment)) {
			return false
		}
	}
	return true
}

func containsMigrationFragmentCounts(normalized string, minimumCounts map[string]int) bool {
	for fragment, minimum := range minimumCounts {
		if strings.Count(normalized, normalizeMigrationDefinition(fragment)) < minimum {
			return false
		}
	}
	return true
}

func validateTaskRunRecoveryCaptureSchema(db *sql.DB, dbType string) error {
	columns := []struct {
		name         string
		sqliteType   string
		postgresType string
		maxLength    int64
		defaultSQL   string
	}{
		{name: "backup_capture_layout", sqliteType: "varchar(32)", postgresType: "character varying", maxLength: 32, defaultSQL: "''"},
		{name: "backup_capture_root", sqliteType: "varchar(512)", postgresType: "character varying", maxLength: 512, defaultSQL: "''"},
		{name: "backup_capture_manifest", sqliteType: "text", postgresType: "text", defaultSQL: "''"},
		{name: "backup_generation_state", sqliteType: "varchar(16)", postgresType: "character varying", maxLength: 16, defaultSQL: "''"},
		{name: "backup_source_run_id", sqliteType: "integer", postgresType: "bigint", defaultSQL: "0"},
	}
	for _, column := range columns {
		contract, err := migrationColumnContractOf(db, dbType, "task_runs", column.name)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("missing_task_run_recovery_capture_column")
			}
			return errors.New("catalog_query_failed")
		}
		wantType := column.sqliteType
		if dbType == "postgres" {
			wantType = column.postgresType
			if column.maxLength > 0 && contract.maxLength != column.maxLength {
				return errors.New("invalid_task_run_recovery_capture_column")
			}
		}
		defaultSQL := normalizeMigrationSQLToken(contract.defaultSQL)
		wantDefault := normalizeMigrationSQLToken(column.defaultSQL)
		if dbType == "postgres" && column.defaultSQL == "''" && column.postgresType == "text" {
			wantDefault = "''::text"
		}
		if dbType == "postgres" && column.defaultSQL == "''" && column.postgresType == "character varying" {
			wantDefault = "''::charactervarying"
		}
		if contract.dataType != wantType || !contract.notNull || defaultSQL != wantDefault {
			return errors.New("invalid_task_run_recovery_capture_column")
		}
	}
	return validateTaskRunRecoveryCaptureAdmission(db, dbType)
}

func validateTaskRunRecoveryCaptureAdmission(db *sql.DB, dbType string) error {
	definition, err := migrationTriggerDefinition(db, dbType, "schema_migrations", taskRunRecoveryCaptureAdmissionTrigger)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_task_run_recovery_capture_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if dbType == "postgres" {
		enabled, enabledErr := migrationTriggerEnabled(db, dbType, "schema_migrations", taskRunRecoveryCaptureAdmissionTrigger)
		if enabledErr != nil {
			return errors.New("catalog_query_failed")
		}
		if !enabled {
			return errors.New("invalid_task_run_recovery_capture_admission_trigger")
		}
	}
	fragments := taskRunRecoveryCaptureSQLiteAdmissionFragments
	if dbType == "postgres" {
		fragments = taskRunRecoveryCapturePostgresAdmissionTriggerFragments
	}
	if !containsMigrationFragments(normalizeMigrationDefinition(definition), fragments) {
		return errors.New("invalid_task_run_recovery_capture_admission_trigger")
	}
	if dbType != "postgres" {
		return nil
	}
	functionDefinition, functionErr := migrationTriggerFunctionDefinition(db, "schema_migrations", taskRunRecoveryCaptureAdmissionTrigger)
	if functionErr != nil {
		if errors.Is(functionErr, sql.ErrNoRows) {
			return errors.New("invalid_task_run_recovery_capture_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if !containsMigrationFragments(normalizeMigrationDefinition(functionDefinition), taskRunRecoveryCapturePostgresAdmissionFunctionFragments) {
		return errors.New("invalid_task_run_recovery_capture_admission_trigger")
	}
	return nil
}

func validateAlertDeliveryIntentSchema(db *sql.DB, dbType string) error {
	alertColumns := []struct {
		name         string
		sqliteType   string
		postgresType string
		maxLength    int64
	}{
		{name: "delivery_decision", sqliteType: "varchar(32)", postgresType: "character varying", maxLength: 32},
		{name: "delivery_reason", sqliteType: "varchar(64)", postgresType: "character varying", maxLength: 64},
		{name: "delivery_decided_at", sqliteType: "datetime", postgresType: "timestamp with time zone"},
	}
	for _, column := range alertColumns {
		contract, err := migrationColumnContractOf(db, dbType, "alerts", column.name)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("missing_alert_delivery_column")
			}
			return errors.New("catalog_query_failed")
		}
		wantType := column.sqliteType
		if dbType == "postgres" {
			wantType = column.postgresType
			if column.maxLength > 0 && contract.maxLength != column.maxLength {
				return errors.New("invalid_alert_delivery_column")
			}
		}
		if contract.dataType != wantType || contract.notNull || normalizeMigrationSQLToken(contract.defaultSQL) != "" {
			return errors.New("invalid_alert_delivery_column")
		}
	}

	deliveryColumns := []struct {
		name         string
		sqliteType   string
		postgresType string
		maxLength    int64
		notNull      bool
		defaultSQL   string
	}{
		{name: "decision", sqliteType: "varchar(16)", postgresType: "character varying", maxLength: 16, notNull: true, defaultSQL: "'deliver'"},
		{name: "delivery_key", sqliteType: "varchar(96)", postgresType: "character varying", maxLength: 96},
		{name: "attempt_id", sqliteType: "varchar(64)", postgresType: "character varying", maxLength: 64},
		{name: "lease_expires_at", sqliteType: "datetime", postgresType: "timestamp with time zone"},
		{name: "updated_at", sqliteType: "datetime", postgresType: "timestamp with time zone", notNull: true, defaultSQL: "'1970-01-01 00:00:00'"},
	}
	for _, column := range deliveryColumns {
		contract, err := migrationColumnContractOf(db, dbType, "alert_deliveries", column.name)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("missing_alert_delivery_column")
			}
			return errors.New("catalog_query_failed")
		}
		wantType := column.sqliteType
		if dbType == "postgres" {
			wantType = column.postgresType
			if column.maxLength > 0 && contract.maxLength != column.maxLength {
				return errors.New("invalid_alert_delivery_column")
			}
		}
		defaultSQL := normalizeMigrationSQLToken(contract.defaultSQL)
		wantDefault := normalizeMigrationSQLToken(column.defaultSQL)
		if dbType == "postgres" && column.name == "decision" {
			wantDefault = "'deliver'::charactervarying"
		}
		if dbType == "postgres" && column.name == "updated_at" {
			wantDefault = normalizeMigrationSQLToken("now()")
		}
		if contract.dataType != wantType || contract.notNull != column.notNull || defaultSQL != wantDefault {
			return errors.New("invalid_alert_delivery_column")
		}
	}

	deliveryKeyIndex, err := migrationIndexContractOf(db, dbType, "alert_deliveries", "idx_alert_deliveries_delivery_key")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_alert_delivery_key_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(deliveryKeyIndex) ||
		!deliveryKeyIndex.unique ||
		!sameMigrationIndexColumns(deliveryKeyIndex.columns, []string{"delivery_key"}) ||
		normalizeMigrationPredicate(deliveryKeyIndex.predicate) != "delivery_keyisnotnullanddelivery_key<>''" {
		return errors.New("invalid_alert_delivery_key_index")
	}

	claimIndex, err := migrationIndexContractOf(db, dbType, "alert_deliveries", "idx_alert_deliveries_claim")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_alert_delivery_claim_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(claimIndex) ||
		claimIndex.unique ||
		!sameMigrationIndexColumns(claimIndex.columns, []string{"status", "next_retry_at", "lease_expires_at"}) ||
		strings.TrimSpace(claimIndex.predicate) != "" {
		return errors.New("invalid_alert_delivery_claim_index")
	}
	return validateAlertDeliveryIntentAdmission(db, dbType)
}

func validateAlertDeliveryIntentAdmission(db *sql.DB, dbType string) error {
	definition, err := migrationTriggerDefinition(db, dbType, "schema_migrations", alertDeliveryIntentAdmissionTrigger)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_alert_delivery_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if dbType == "postgres" {
		enabled, enabledErr := migrationTriggerEnabled(db, dbType, "schema_migrations", alertDeliveryIntentAdmissionTrigger)
		if enabledErr != nil {
			return errors.New("catalog_query_failed")
		}
		if !enabled {
			return errors.New("invalid_alert_delivery_admission_trigger")
		}
	}
	fragments := alertDeliveryIntentSQLiteAdmissionFragments
	if dbType == "postgres" {
		fragments = alertDeliveryIntentPostgresAdmissionTriggerFragments
	}
	if !containsMigrationFragments(normalizeMigrationDefinition(definition), fragments) {
		return errors.New("invalid_alert_delivery_admission_trigger")
	}
	if dbType != "postgres" {
		return nil
	}
	functionDefinition, functionErr := migrationTriggerFunctionDefinition(db, "schema_migrations", alertDeliveryIntentAdmissionTrigger)
	if functionErr != nil {
		if errors.Is(functionErr, sql.ErrNoRows) {
			return errors.New("invalid_alert_delivery_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if !containsMigrationFragments(normalizeMigrationDefinition(functionDefinition), alertDeliveryIntentPostgresAdmissionFunctionFragments) {
		return errors.New("invalid_alert_delivery_admission_trigger")
	}
	return nil
}

func validateAlertDeliverySuccessSchema(db *sql.DB, dbType string) error {
	sentAt, err := migrationColumnContractOf(db, dbType, "alert_deliveries", "sent_at")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_alert_delivery_success_column")
		}
		return errors.New("catalog_query_failed")
	}
	wantType := "datetime"
	if dbType == "postgres" {
		wantType = "timestamp with time zone"
	}
	if sentAt.dataType != wantType || sentAt.notNull || normalizeMigrationSQLToken(sentAt.defaultSQL) != "" {
		return errors.New("invalid_alert_delivery_success_column")
	}

	index, err := migrationIndexContractOf(db, dbType, "task_runs", "idx_task_runs_backup_source_run_id")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_task_run_backup_source_run_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(index) ||
		index.unique ||
		!sameMigrationIndexColumns(index.columns, []string{"backup_source_run_id"}) ||
		strings.TrimSpace(index.predicate) != "" {
		return errors.New("invalid_task_run_backup_source_run_index")
	}
	return validateAlertDeliverySuccessAdmission(db, dbType)
}

func validateAlertDeliverySuccessAdmission(db *sql.DB, dbType string) error {
	definition, err := migrationTriggerDefinition(db, dbType, "schema_migrations", alertDeliverySuccessAdmissionTrigger)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_alert_delivery_success_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if dbType == "postgres" {
		enabled, enabledErr := migrationTriggerEnabled(db, dbType, "schema_migrations", alertDeliverySuccessAdmissionTrigger)
		if enabledErr != nil {
			return errors.New("catalog_query_failed")
		}
		if !enabled {
			return errors.New("invalid_alert_delivery_success_admission_trigger")
		}
	}
	fragments := alertDeliverySuccessSQLiteAdmissionFragments
	if dbType == "postgres" {
		fragments = alertDeliverySuccessPostgresAdmissionTriggerFragments
	}
	if !containsMigrationFragments(normalizeMigrationDefinition(definition), fragments) {
		return errors.New("invalid_alert_delivery_success_admission_trigger")
	}
	if dbType != "postgres" {
		return nil
	}
	functionDefinition, functionErr := migrationTriggerFunctionDefinition(db, "schema_migrations", alertDeliverySuccessAdmissionTrigger)
	if functionErr != nil {
		if errors.Is(functionErr, sql.ErrNoRows) {
			return errors.New("invalid_alert_delivery_success_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if !containsMigrationFragments(
		normalizeMigrationDefinition(functionDefinition),
		alertDeliverySuccessPostgresAdmissionFunctionFragments,
	) {
		return errors.New("invalid_alert_delivery_success_admission_trigger")
	}
	return nil
}

func lifecycleSQLiteGuardDefinitionExact(definition string, contract lifecycleEffectClaimAuditSlotTriggerContract) bool {
	begin := migrationSQLKeywordIndex(definition, "begin", 0)
	if begin < 0 {
		return false
	}
	end := migrationSQLKeywordLastIndex(definition, "end", begin+len("begin"))
	if end < 0 {
		return false
	}

	prefix := definition[:begin]
	when := migrationSQLKeywordIndex(prefix, "when", 0)
	header := prefix
	actualWhen := ""
	if when >= 0 {
		header = prefix[:when]
		actualWhen = prefix[when+len("when"):]
	}
	expectedHeader := fmt.Sprintf(
		"CREATE TRIGGER %s %s ON %s",
		contract.name,
		contract.triggerFragments[0],
		contract.table,
	)
	if normalizeMigrationGuardText(header) != normalizeMigrationGuardText(expectedHeader) ||
		normalizeMigrationGuardText(actualWhen) != normalizeMigrationGuardText(contract.sqliteWhen) {
		return false
	}

	body := definition[begin+len("begin") : end]
	if normalizeMigrationGuardText(body) != normalizeMigrationGuardText(contract.sqliteBody) {
		return false
	}
	return strings.Trim(strings.TrimSpace(definition[end+len("end"):]), "; \t\r\n") == ""
}
func lifecyclePostgresGuardDefinitionExact(
	definition string,
	contract lifecycleEffectClaimAuditSlotTriggerContract,
) bool {
	normalized := strings.TrimSuffix(strings.TrimSpace(normalizeMigrationGuardText(definition)), ";")
	tokens := strings.Fields(normalized)
	event := strings.Fields(normalizeMigrationGuardText(contract.triggerFragments[0]))
	eventStart := 3
	eventEnd := eventStart + len(event)
	on := eventEnd
	if len(event) == 0 || len(tokens) != on+8 {
		return false
	}
	if tokens[0] != "create" ||
		tokens[1] != "trigger" ||
		tokens[2] != migrationCatalogIdentifier("postgres", contract.name) {
		return false
	}
	for index, want := range event {
		if tokens[eventStart+index] != want {
			return false
		}
	}
	if tokens[on] != "on" ||
		migrationUnqualifiedCatalogIdentifier(tokens[on+1]) != contract.table ||
		tokens[on+2] != "for" ||
		tokens[on+3] != "each" ||
		tokens[on+4] != "row" ||
		tokens[on+5] != "execute" ||
		tokens[on+6] != "function" {
		return false
	}
	function := strings.TrimSuffix(tokens[on+7], "()")
	return migrationUnqualifiedCatalogIdentifier(function) ==
		migrationCatalogIdentifier("postgres", contract.postgresFunctionName)
}

func migrationUnqualifiedCatalogIdentifier(identifier string) string {
	identifier = strings.Trim(identifier, `"`)
	if dot := strings.LastIndex(identifier, "."); dot >= 0 {
		identifier = identifier[dot+1:]
	}
	return strings.Trim(identifier, `"`)
}

func normalizeMigrationGuardBody(body string) string {
	return strings.TrimSuffix(strings.TrimSpace(normalizeMigrationGuardText(body)), ";")
}

func lifecyclePostgresGuardFunctionDefinitionExact(
	definition string,
	contract lifecycleEffectClaimAuditSlotTriggerContract,
) bool {
	body, ok := migrationPostgresFunctionBody(definition)
	if !ok {
		return false
	}
	return normalizeMigrationGuardBody(body) == normalizeMigrationGuardBody(contract.postgresFunctionBody)
}

func migrationPostgresFunctionBody(definition string) (string, bool) {
	as := migrationSQLKeywordIndex(definition, "as", 0)
	if as < 0 {
		return "", false
	}
	tagStartRel := strings.Index(definition[as+len("as"):], "$")
	if tagStartRel < 0 {
		return "", false
	}
	tagStart := as + len("as") + tagStartRel
	tagEndRel := strings.Index(definition[tagStart+1:], "$")
	if tagEndRel < 0 {
		return "", false
	}
	tag := definition[tagStart : tagStart+1+tagEndRel+1]
	bodyStart := tagStart + len(tag)
	bodyEnd := strings.LastIndex(definition, tag)
	if bodyEnd <= bodyStart {
		return "", false
	}
	if strings.Trim(strings.TrimSpace(definition[bodyEnd+len(tag):]), "; \t\r\n") != "" {
		return "", false
	}
	return definition[bodyStart:bodyEnd], true
}

func migrationSQLKeywordIndex(definition, keyword string, start int) int {
	if start < 0 {
		start = 0
	}
	definition = strings.ToLower(definition)
	keyword = strings.ToLower(keyword)
	for start < len(definition) {
		offset := strings.Index(definition[start:], keyword)
		if offset < 0 {
			return -1
		}
		index := start + offset
		end := index + len(keyword)
		if (index == 0 || !migrationSQLWordCharacter(definition[index-1])) &&
			(end == len(definition) || !migrationSQLWordCharacter(definition[end])) {
			return index
		}
		start = end
	}
	return -1
}

func migrationSQLKeywordLastIndex(definition, keyword string, start int) int {
	last := -1
	for index := migrationSQLKeywordIndex(definition, keyword, start); index >= 0; {
		last = index
		index = migrationSQLKeywordIndex(definition, keyword, index+len(keyword))
	}
	return last
}

func migrationSQLWordCharacter(character byte) bool {
	return (character >= 'a' && character <= 'z') ||
		(character >= '0' && character <= '9') ||
		character == '_'
}

func normalizeMigrationGuardText(definition string) string {
	return normalizeMigrationDefinition(stripMigrationSQLComments(definition))
}

func stripMigrationSQLComments(definition string) string {
	var builder strings.Builder
	builder.Grow(len(definition))
	inSingleQuote := false
	inDoubleQuote := false
	for index := 0; index < len(definition); {
		character := definition[index]
		if inSingleQuote {
			builder.WriteByte(character)
			index++
			if character == '\'' {
				if index < len(definition) && definition[index] == '\'' {
					builder.WriteByte(definition[index])
					index++
				} else {
					inSingleQuote = false
				}
			}
			continue
		}
		if inDoubleQuote {
			builder.WriteByte(character)
			index++
			if character == '"' {
				if index < len(definition) && definition[index] == '"' {
					builder.WriteByte(definition[index])
					index++
				} else {
					inDoubleQuote = false
				}
			}
			continue
		}
		if character == '\'' {
			inSingleQuote = true
			builder.WriteByte(character)
			index++
			continue
		}
		if character == '"' {
			inDoubleQuote = true
			builder.WriteByte(character)
			index++
			continue
		}
		if character == '-' && index+1 < len(definition) && definition[index+1] == '-' {
			index += 2
			for index < len(definition) && definition[index] != '\n' {
				index++
			}
			continue
		}
		if character == '/' && index+1 < len(definition) && definition[index+1] == '*' {
			index += 2
			for index+1 < len(definition) &&
				(definition[index] != '*' || definition[index+1] != '/') {
				index++
			}
			if index+1 < len(definition) {
				index += 2
			}
			continue
		}
		builder.WriteByte(character)

		index++
	}
	return builder.String()
}

func validateLifecycleEffectClaimCheckDefinitions(
	dbType string,
	checks []migrationCheckDefinition,
	id32Columns,
	digest64Columns []string,
) error {
	expected := make([]string, 0, len(id32Columns)+len(digest64Columns)+2)
	for _, column := range id32Columns {
		expected = append(expected, lifecycleCanonicalHexCheckExpression(dbType, column, 32))
	}
	for _, column := range digest64Columns {
		expected = append(expected, lifecycleCanonicalHexCheckExpression(dbType, column, 64))
	}
	switch dbType {
	case "sqlite":
		expected = append(expected,
			normalizeMigrationPredicate("transition_revision > 0"),
			normalizeMigrationPredicate("state IN ('in_flight', 'uncertain', 'proven')"),
		)
	case "postgres":
		expected = append(expected,
			normalizeMigrationPredicate("transition_revision > 0"),
			normalizeMigrationPredicate("state = ANY (ARRAY['in_flight', 'uncertain', 'proven'])"),
		)
	default:
		return errors.New("catalog_query_failed")
	}
	if !migrationCheckMultisetExact(dbType, checks, expected) {
		return errors.New("invalid_lifecycle_effect_claim_check")
	}
	return nil
}

func validateLifecycleAuditSlotCheckDefinitions(
	dbType string,
	checks []migrationCheckDefinition,
) error {
	var expected []string
	switch dbType {
	case "sqlite":
		expected = []string{
			lifecycleCanonicalHexCheckExpression(dbType, "id", 32),
			lifecycleCanonicalHexCheckExpression(dbType, "attempt_id", 32),
			normalizeMigrationPredicate("status IN ('deleted', 'already_absent', 'blocked', 'identity_conflict')"),
		}
	case "postgres":
		expected = []string{
			lifecycleCanonicalHexCheckExpression(dbType, "id", 32),
			lifecycleCanonicalHexCheckExpression(dbType, "attempt_id", 32),
			normalizeMigrationPredicate("status = ANY (ARRAY['deleted', 'already_absent', 'blocked', 'identity_conflict'])"),
		}
	default:
		return errors.New("catalog_query_failed")
	}
	if !migrationCheckMultisetExact(dbType, checks, expected) {
		return errors.New("invalid_lifecycle_audit_slot_check")
	}
	return nil
}

func lifecycleCanonicalHexCheckExpression(dbType, column string, length int64) string {
	if dbType == "sqlite" {
		return normalizeMigrationPredicate(
			fmt.Sprintf("length(%s) = %d AND %s NOT GLOB '*[^0-9a-f]*'", column, length, column),
		)
	}
	return normalizeMigrationPredicate(fmt.Sprintf("%s ~ '^[0-9a-f]{%d}$'", column, length))
}

func migrationCheckMultisetExact(
	dbType string,
	checks []migrationCheckDefinition,
	expected []string,
) bool {
	if len(checks) != len(expected) {
		return false
	}
	gotCounts := make(map[string]int, len(checks))
	for _, check := range checks {
		if dbType == "postgres" && !check.validated {
			return false
		}
		gotCounts[normalizeMigrationCheckExpression(dbType, check.expression)]++
	}
	wantCounts := make(map[string]int, len(expected))
	for _, expression := range expected {
		wantCounts[normalizeMigrationCheckExpression(dbType, expression)]++
	}
	if len(gotCounts) != len(wantCounts) {
		return false
	}
	for expression, count := range wantCounts {
		if gotCounts[expression] != count {
			return false
		}
	}
	return true
}

func normalizeMigrationCheckExpression(dbType, expression string) string {
	normalized := normalizeMigrationPredicate(expression)
	if dbType == "postgres" {
		normalized = strings.ReplaceAll(normalized, "::bigint", "")
		normalized = strings.ReplaceAll(normalized, "::integer", "")
	}
	return normalized
}

func validateLifecycleColumn(db *sql.DB, dbType, table, column, sqliteType, postgresType string, maxLength int64) error {
	contract, err := migrationColumnContractOf(db, dbType, table, column)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_lifecycle_effect_claim_audit_slot_column")
		}
		return errors.New("catalog_query_failed")
	}
	wantType := sqliteType
	if dbType == "postgres" {
		wantType = postgresType
		if maxLength > 0 && contract.maxLength != maxLength {
			return errors.New("invalid_lifecycle_effect_claim_audit_slot_column")
		}
	}
	if contract.dataType != wantType || !contract.notNull || normalizeMigrationSQLToken(contract.defaultSQL) != "" {
		return errors.New("invalid_lifecycle_effect_claim_audit_slot_column")
	}
	return nil
}

func sameMigrationIndexColumns(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range got {
		if got[index] != want[index] {
			return false
		}
	}
	return true
}

type migrationColumnContract struct {
	dataType   string
	maxLength  int64
	notNull    bool
	defaultSQL string
}

func validateDrillDurableRecoveryColumns(db *sql.DB, dbType string) error {
	owner, err := migrationColumnContractOf(db, dbType, "restore_drill_evidences", "recovery_owner_id")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_drill_recovery_owner_column")
		}
		return errors.New("catalog_query_failed")
	}
	ownerDefault := normalizeMigrationSQLToken(owner.defaultSQL)
	ownerTypeOK := owner.dataType == "text" && dbType == "sqlite"
	if dbType == "postgres" {
		ownerTypeOK = owner.dataType == "character varying" && owner.maxLength == 64
	}
	if !ownerTypeOK || !owner.notNull || (ownerDefault != "''" && ownerDefault != "''::charactervarying") {
		return errors.New("invalid_drill_recovery_owner_column")
	}

	lease, err := migrationColumnContractOf(db, dbType, "restore_drill_evidences", "recovery_lease_until")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_drill_recovery_lease_column")
		}
		return errors.New("catalog_query_failed")
	}
	leaseTypeOK := lease.dataType == "datetime" && dbType == "sqlite"
	if dbType == "postgres" {
		leaseTypeOK = lease.dataType == "timestamp with time zone"
	}
	if !leaseTypeOK || lease.notNull || normalizeMigrationSQLToken(lease.defaultSQL) != "" {
		return errors.New("invalid_drill_recovery_lease_column")
	}
	return nil
}

type migrationIndexContract struct {
	unique    bool
	valid     bool
	ready     bool
	live      bool
	columns   []string
	predicate string
}

func migrationIndexUsable(contract migrationIndexContract) bool {
	return contract.valid && contract.ready && contract.live
}

func validateDrillDurableRecoveryIndexes(db *sql.DB, dbType string) error {
	active, err := migrationIndexContractOf(db, dbType, "task_runs", "idx_task_runs_active_drill")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_active_drill_index")
		}
		return errors.New("catalog_query_failed")
	}
	wantPredicate := "trigger_type='drill'andstatusin'pending','running','retrying'"
	if dbType == "postgres" {
		wantPredicate = "trigger_type='drill'andstatus=anyarray['pending','running','retrying']"
	}
	if !migrationIndexUsable(active) ||
		!active.unique || strings.Join(active.columns, ",") != "task_id" || normalizeMigrationPredicate(active.predicate) != wantPredicate {
		return errors.New("invalid_active_drill_index")
	}

	lease, err := migrationIndexContractOf(db, dbType, "restore_drill_evidences", "idx_restore_drill_recovery_lease")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_drill_recovery_lease_index")
		}
		return errors.New("catalog_query_failed")
	}
	if !migrationIndexUsable(lease) ||
		lease.unique || strings.Join(lease.columns, ",") != "recovery_lease_until" || strings.TrimSpace(lease.predicate) != "" {
		return errors.New("invalid_drill_recovery_lease_index")
	}
	return nil
}

func validateDrillDurableRecoveryAdmission(db *sql.DB, dbType string) error {
	definition, err := migrationTriggerDefinition(db, dbType, "schema_migrations", drillDurableRecoveryAdmissionTrigger)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_drill_recovery_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if dbType == "postgres" {
		enabled, enabledErr := migrationTriggerEnabled(db, dbType, "schema_migrations", drillDurableRecoveryAdmissionTrigger)
		if enabledErr != nil {
			return errors.New("catalog_query_failed")
		}
		if !enabled {
			return errors.New("invalid_drill_recovery_admission_trigger")
		}
	}
	fragments := drillDurableRecoverySQLiteAdmissionFragments
	if dbType == "postgres" {
		fragments = drillDurableRecoveryPostgresAdmissionTriggerFragments
	}
	definition = normalizeMigrationDefinition(definition)
	for _, fragment := range fragments {
		if !strings.Contains(definition, fragment) {
			return errors.New("invalid_drill_recovery_admission_trigger")
		}
	}
	if dbType != "postgres" {
		return nil
	}

	functionDefinition, functionErr := migrationTriggerFunctionDefinition(
		db,
		"schema_migrations",
		drillDurableRecoveryAdmissionTrigger,
	)
	if functionErr != nil {
		if errors.Is(functionErr, sql.ErrNoRows) {
			return errors.New("invalid_drill_recovery_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	functionDefinition = normalizeMigrationDefinition(functionDefinition)
	for _, fragment := range drillDurableRecoveryPostgresAdmissionFunctionFragments {
		if !strings.Contains(functionDefinition, fragment) {
			return errors.New("invalid_drill_recovery_admission_trigger")
		}
	}
	return nil
}

func validatePlainTextContentAdmission(db *sql.DB, dbType string) error {
	definition, err := migrationTriggerDefinition(db, dbType, "schema_migrations", plainTextContentAdmissionTrigger)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_plain_text_content_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if dbType == "postgres" {
		enabled, enabledErr := migrationTriggerEnabled(db, dbType, "schema_migrations", plainTextContentAdmissionTrigger)
		if enabledErr != nil {
			return errors.New("catalog_query_failed")
		}
		if !enabled {
			return errors.New("invalid_plain_text_content_admission_trigger")
		}
	}

	fragments := plainTextContentSQLiteAdmissionFragments
	if dbType == "postgres" {
		fragments = plainTextContentPostgresAdmissionTriggerFragments
	}
	definition = normalizeMigrationDefinition(definition)
	for _, fragment := range fragments {
		if !strings.Contains(definition, fragment) {
			return errors.New("invalid_plain_text_content_admission_trigger")
		}
	}

	if dbType == "postgres" {
		functionDefinition, functionErr := migrationTriggerFunctionDefinition(
			db,
			"schema_migrations",
			plainTextContentAdmissionTrigger,
		)
		if functionErr != nil {
			if errors.Is(functionErr, sql.ErrNoRows) {
				return errors.New("invalid_plain_text_content_admission_trigger")
			}
			return errors.New("catalog_query_failed")
		}
		functionDefinition = normalizeMigrationDefinition(functionDefinition)
		for _, fragment := range plainTextContentPostgresAdmissionFunctionFragments {
			if !strings.Contains(functionDefinition, fragment) {
				return errors.New("invalid_plain_text_content_admission_trigger")
			}
		}
	}
	return nil
}

func validateBackupFocusRetirementAdmission(db *sql.DB, dbType string) error {
	if dbType == "sqlite" {
		for _, trigger := range []struct {
			name  string
			event string
		}{
			{name: backupFocusRetirementAdmissionTrigger, event: "BEFORE INSERT"},
			{name: backupFocusRetirementUpdateAdmissionTrigger, event: "BEFORE UPDATE"},
		} {
			definition, err := migrationTriggerDefinition(db, dbType, "schema_migrations", trigger.name)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return errors.New("missing_backup_focus_retirement_admission_trigger")
				}
				return errors.New("catalog_query_failed")
			}
			if !backupFocusRetirementSQLiteGuardDefinitionExact(definition, trigger.name, trigger.event) {
				return errors.New("invalid_backup_focus_retirement_admission_trigger")
			}
		}
		return nil
	}

	definition, err := migrationTriggerDefinition(
		db,
		dbType,
		"schema_migrations",
		backupFocusRetirementAdmissionTrigger,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_backup_focus_retirement_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	enabled, enabledErr := migrationTriggerEnabled(
		db,
		dbType,
		"schema_migrations",
		backupFocusRetirementAdmissionTrigger,
	)
	if enabledErr != nil {
		return errors.New("catalog_query_failed")
	}
	if !enabled || !backupFocusRetirementPostgresTriggerDefinitionExact(definition) {
		return errors.New("invalid_backup_focus_retirement_admission_trigger")
	}

	functionDefinition, functionErr := migrationTriggerFunctionDefinition(
		db,
		"schema_migrations",
		backupFocusRetirementAdmissionTrigger,
	)
	if functionErr != nil {
		if errors.Is(functionErr, sql.ErrNoRows) {
			return errors.New("invalid_backup_focus_retirement_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if !backupFocusRetirementPostgresFunctionDefinitionExact(functionDefinition) {
		return errors.New("invalid_backup_focus_retirement_admission_trigger")
	}
	return nil
}

func backupFocusRetirementSQLiteGuardDefinitionExact(
	definition,
	triggerName,
	event string,
) bool {
	return lifecycleSQLiteGuardDefinitionExact(definition, lifecycleEffectClaimAuditSlotTriggerContract{
		table:            "schema_migrations",
		name:             triggerName,
		triggerFragments: []string{event},
		sqliteWhen:       backupFocusRetirementSQLiteAdmissionWhen,
		sqliteBody:       backupFocusRetirementSQLiteAdmissionBody,
	})
}

func backupFocusRetirementPostgresTriggerDefinitionExact(definition string) bool {
	return lifecyclePostgresGuardDefinitionExact(definition, lifecycleEffectClaimAuditSlotTriggerContract{
		table:                "schema_migrations",
		name:                 backupFocusRetirementAdmissionTrigger,
		triggerFragments:     []string{"BEFORE INSERT OR UPDATE"},
		postgresFunctionName: backupFocusRetirementAdmissionFunction,
	})
}

func backupFocusRetirementPostgresFunctionDefinitionExact(definition string) bool {
	body, ok := migrationPostgresFunctionBody(definition)
	return ok && normalizeMigrationGuardBody(body) ==
		normalizeMigrationGuardBody(backupFocusRetirementPostgresAdmissionBody)
}
func validateCronBackupHealthSchema(db *sql.DB, dbType string) error {
	const (
		healthTable = "cron_backup_health"
		usageTable  = "cron_backup_health_usage"
	)
	if err := validateCronBackupAlertErrorCodeColumn(db, dbType); err != nil {
		return err
	}

	healthExists, err := migrationRelationExists(db, dbType, healthTable, "table")
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if !healthExists {
		return errors.New("missing_cron_backup_health_table")
	}
	usageExists, err := migrationRelationExists(db, dbType, usageTable, "table")
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if !usageExists {
		return errors.New("missing_cron_backup_health_usage_table")
	}

	healthColumns, err := migrationColumnCount(db, dbType, healthTable)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if healthColumns != 7 {
		return errors.New("invalid_cron_backup_health_columns")
	}
	usageColumns, err := migrationColumnCount(db, dbType, usageTable)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if usageColumns != 1 {
		return errors.New("invalid_cron_backup_health_usage_columns")
	}

	healthPrimaryKey, err := migrationPrimaryKeyColumns(db, dbType, healthTable)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if !sameMigrationIndexColumns(healthPrimaryKey, []string{"source_key"}) {
		return errors.New("invalid_cron_backup_health_primary_key")
	}
	usagePrimaryKey, err := migrationPrimaryKeyColumns(db, dbType, usageTable)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if !sameMigrationIndexColumns(usagePrimaryKey, []string{"id"}) {
		return errors.New("invalid_cron_backup_health_usage_primary_key")
	}

	type columnContract struct {
		name         string
		sqliteType   string
		postgresType string
		notNull      bool
		defaultSQL   string
	}
	columns := []columnContract{
		{name: "source_key", sqliteType: "text", postgresType: "text", notNull: true, defaultSQL: ""},
		{name: "source_id", sqliteType: "text", postgresType: "text", notNull: true, defaultSQL: "''"},
		{name: "highest_revision", sqliteType: "integer", postgresType: "bigint", notNull: true, defaultSQL: "0"},
		{name: "enrolled_at", sqliteType: "datetime", postgresType: "timestamp with time zone", notNull: true, defaultSQL: ""},
		{name: "fault_active", sqliteType: "boolean", postgresType: "boolean", notNull: true, defaultSQL: "0"},
		{name: "alert_id", sqliteType: "integer", postgresType: "integer", notNull: false, defaultSQL: ""},
		{name: "updated_at", sqliteType: "datetime", postgresType: "timestamp with time zone", notNull: true, defaultSQL: ""},
	}
	for _, want := range columns {
		got, columnErr := migrationColumnContractOf(db, dbType, healthTable, want.name)
		if columnErr != nil {
			if errors.Is(columnErr, sql.ErrNoRows) {
				return errors.New("missing_cron_backup_health_column")
			}
			return errors.New("catalog_query_failed")
		}
		expectedType := want.sqliteType
		expectedDefault := want.defaultSQL
		if dbType == "postgres" {
			expectedType = want.postgresType
			if want.name == "fault_active" {
				expectedDefault = "false"
			}
		}
		if got.dataType != expectedType ||
			got.notNull != want.notNull ||
			!migrationCronBackupHealthDefaultEqual(dbType, got.defaultSQL, expectedDefault) {
			return errors.New("invalid_cron_backup_health_column")
		}
	}
	usageID, usageIDErr := migrationColumnContractOf(db, dbType, usageTable, "id")
	if usageIDErr != nil {
		if errors.Is(usageIDErr, sql.ErrNoRows) {
			return errors.New("missing_cron_backup_health_usage_column")
		}
		return errors.New("catalog_query_failed")
	}
	usageType := "integer"
	if usageID.dataType != usageType || !usageID.notNull ||
		!migrationCronBackupHealthDefaultEqual(dbType, usageID.defaultSQL, "") {
		return errors.New("invalid_cron_backup_health_usage_column")
	}

	checks, err := migrationTableCheckDefinitions(db, dbType, healthTable)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	healthChecks := []string{
		"length(source_key) = 64 AND source_key NOT GLOB '*[^0-9a-f]*'",
		"source_id = '' OR (length(source_id) = 32 AND source_id NOT GLOB '*[^0-9a-f]*')",
		"highest_revision >= 0",
		"fault_active = 0 OR alert_id IS NOT NULL",
	}
	if dbType == "postgres" {
		healthChecks = []string{
			"length(source_key) = 64 AND source_key ~ '^[0-9a-f]{64}$'",
			"source_id = '' OR source_id ~ '^[0-9a-f]{32}$'",
			"highest_revision >= 0",
			"NOT fault_active OR alert_id IS NOT NULL",
		}
	}
	if !migrationCheckMultisetExact(dbType, checks, healthChecks) {
		return errors.New("invalid_cron_backup_health_checks")
	}
	usageChecks, err := migrationTableCheckDefinitions(db, dbType, usageTable)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if !migrationCheckMultisetExact(dbType, usageChecks, []string{"id = 1"}) {
		return errors.New("invalid_cron_backup_health_usage_check")
	}

	foreignKeys, err := migrationForeignKeyCount(db, dbType, healthTable)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if foreignKeys != 1 {
		return errors.New("invalid_cron_backup_health_foreign_key")
	}
	foreignKeyValid, err := migrationForeignKeyExists(db, dbType, healthTable, "alert_id", "alerts")
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if !foreignKeyValid {
		return errors.New("invalid_cron_backup_health_foreign_key")
	}

	if dbType == "sqlite" {
		for _, trigger := range []struct {
			name  string
			event string
		}{
			{name: cronBackupHealthAdmissionTrigger, event: "BEFORE INSERT"},
			{name: cronBackupHealthUpdateAdmissionTrigger, event: "BEFORE UPDATE"},
		} {
			definition, triggerErr := migrationTriggerDefinition(db, dbType, "schema_migrations", trigger.name)
			if triggerErr != nil {
				if errors.Is(triggerErr, sql.ErrNoRows) {
					return errors.New("missing_cron_backup_health_admission_trigger")
				}
				return errors.New("catalog_query_failed")
			}
			if !cronBackupHealthSQLiteGuardDefinitionExact(definition, trigger.name, trigger.event) {
				return errors.New("invalid_cron_backup_health_admission_trigger")
			}
		}
		return nil
	}

	definition, triggerErr := migrationTriggerDefinition(
		db, dbType, "schema_migrations", cronBackupHealthAdmissionTrigger,
	)
	if triggerErr != nil {
		if errors.Is(triggerErr, sql.ErrNoRows) {
			return errors.New("missing_cron_backup_health_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	enabled, enabledErr := migrationTriggerEnabled(
		db, dbType, "schema_migrations", cronBackupHealthAdmissionTrigger,
	)
	if enabledErr != nil {
		return errors.New("catalog_query_failed")
	}
	if !enabled || !cronBackupHealthPostgresTriggerDefinitionExact(definition) {
		return errors.New("invalid_cron_backup_health_admission_trigger")
	}
	functionDefinition, functionErr := migrationTriggerFunctionDefinition(
		db, "schema_migrations", cronBackupHealthAdmissionTrigger,
	)
	if functionErr != nil {
		if errors.Is(functionErr, sql.ErrNoRows) {
			return errors.New("invalid_cron_backup_health_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if !cronBackupHealthPostgresFunctionDefinitionExact(functionDefinition) {
		return errors.New("invalid_cron_backup_health_admission_trigger")
	}
	return nil
}

func validateCronBackupAlertErrorCodeColumn(db *sql.DB, dbType string) error {
	contract, err := migrationColumnContractOf(db, dbType, "alerts", "error_code")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_cron_backup_alert_error_code_column")
		}
		return errors.New("catalog_query_failed")
	}
	if !contract.notNull || normalizeMigrationSQLToken(contract.defaultSQL) != "" {
		return errors.New("invalid_cron_backup_alert_error_code_column")
	}
	if dbType == "postgres" {
		if contract.dataType != "character varying" || contract.maxLength != 128 {
			return errors.New("invalid_cron_backup_alert_error_code_column")
		}
		return nil
	}
	if contract.dataType != "varchar(64)" {
		return errors.New("invalid_cron_backup_alert_error_code_column")
	}
	return nil
}

func migrationCronBackupHealthDefaultEqual(dbType, got, want string) bool {
	got = normalizeMigrationSQLToken(got)
	want = normalizeMigrationSQLToken(want)
	if dbType == "postgres" {
		got = strings.TrimSuffix(got, "::text")
	}
	return got == want
}

func cronBackupHealthSQLiteGuardDefinitionExact(
	definition,
	triggerName,
	event string,
) bool {
	return lifecycleSQLiteGuardDefinitionExact(definition, lifecycleEffectClaimAuditSlotTriggerContract{
		table:            "schema_migrations",
		name:             triggerName,
		triggerFragments: []string{event},
		sqliteWhen:       cronBackupHealthSQLiteAdmissionWhen,
		sqliteBody:       cronBackupHealthSQLiteAdmissionBody,
	})
}

func cronBackupHealthPostgresTriggerDefinitionExact(definition string) bool {
	return lifecyclePostgresGuardDefinitionExact(definition, lifecycleEffectClaimAuditSlotTriggerContract{
		table:                "schema_migrations",
		name:                 cronBackupHealthAdmissionTrigger,
		triggerFragments:     []string{"BEFORE INSERT OR UPDATE"},
		postgresFunctionName: cronBackupHealthAdmissionFunction,
	})
}

func cronBackupHealthPostgresFunctionDefinitionExact(definition string) bool {
	body, ok := migrationPostgresFunctionBody(definition)
	return ok && normalizeMigrationGuardBody(body) ==
		normalizeMigrationGuardBody(cronBackupHealthPostgresAdmissionBody)
}

func validateServiceMonitorRetirementAdmission(db *sql.DB, dbType string) error {
	if dbType == "sqlite" {
		for _, trigger := range []struct {
			name  string
			event string
		}{
			{name: serviceMonitorRetirementAdmissionTrigger, event: "BEFORE INSERT"},
			{name: serviceMonitorRetirementUpdateAdmissionTrigger, event: "BEFORE UPDATE"},
		} {
			definition, err := migrationTriggerDefinition(db, dbType, "schema_migrations", trigger.name)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return errors.New("missing_service_monitor_retirement_admission_trigger")
				}
				return errors.New("catalog_query_failed")
			}
			if !serviceMonitorRetirementSQLiteGuardDefinitionExact(definition, trigger.name, trigger.event) {
				return errors.New("invalid_service_monitor_retirement_admission_trigger")
			}
		}
		return nil
	}

	definition, err := migrationTriggerDefinition(
		db,
		dbType,
		"schema_migrations",
		serviceMonitorRetirementAdmissionTrigger,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_service_monitor_retirement_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	enabled, enabledErr := migrationTriggerEnabled(
		db,
		dbType,
		"schema_migrations",
		serviceMonitorRetirementAdmissionTrigger,
	)
	if enabledErr != nil {
		return errors.New("catalog_query_failed")
	}
	if !enabled || !serviceMonitorRetirementPostgresTriggerDefinitionExact(definition) {
		return errors.New("invalid_service_monitor_retirement_admission_trigger")
	}

	functionDefinition, functionErr := migrationTriggerFunctionDefinition(
		db,
		"schema_migrations",
		serviceMonitorRetirementAdmissionTrigger,
	)
	if functionErr != nil {
		if errors.Is(functionErr, sql.ErrNoRows) {
			return errors.New("invalid_service_monitor_retirement_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if !serviceMonitorRetirementPostgresFunctionDefinitionExact(functionDefinition) {
		return errors.New("invalid_service_monitor_retirement_admission_trigger")
	}
	return nil
}

func serviceMonitorRetirementSQLiteGuardDefinitionExact(
	definition,
	triggerName,
	event string,
) bool {
	return lifecycleSQLiteGuardDefinitionExact(definition, lifecycleEffectClaimAuditSlotTriggerContract{
		table:            "schema_migrations",
		name:             triggerName,
		triggerFragments: []string{event},
		sqliteWhen:       serviceMonitorRetirementSQLiteAdmissionWhen,
		sqliteBody:       serviceMonitorRetirementSQLiteAdmissionBody,
	})
}

func serviceMonitorRetirementPostgresTriggerDefinitionExact(definition string) bool {
	return lifecyclePostgresGuardDefinitionExact(definition, lifecycleEffectClaimAuditSlotTriggerContract{
		table:                "schema_migrations",
		name:                 serviceMonitorRetirementAdmissionTrigger,
		triggerFragments:     []string{"BEFORE INSERT OR UPDATE"},
		postgresFunctionName: serviceMonitorRetirementAdmissionFunction,
	})
}

func serviceMonitorRetirementPostgresFunctionDefinitionExact(definition string) bool {
	body, ok := migrationPostgresFunctionBody(definition)
	return ok && normalizeMigrationGuardBody(body) ==
		normalizeMigrationGuardBody(serviceMonitorRetirementPostgresAdmissionBody)
}

func normalizeMigrationDefinition(definition string) string {
	return strings.Join(strings.Fields(strings.ToLower(definition)), " ")
}

func normalizeMigrationSQLToken(definition string) string {
	definition = strings.ToLower(definition)
	replacer := strings.NewReplacer(" ", "", "\t", "", "\r", "", "\n", "", "(", "", ")", "")
	return replacer.Replace(definition)
}

func normalizeMigrationPredicate(predicate string) string {
	predicate = strings.ToLower(predicate)
	predicate = strings.ReplaceAll(predicate, "::character varying[]", "")
	predicate = strings.ReplaceAll(predicate, "::text[]", "")
	predicate = strings.ReplaceAll(predicate, "::character varying", "")
	predicate = strings.ReplaceAll(predicate, "::text", "")
	replacer := strings.NewReplacer(
		" ", "",
		"\t", "",
		"\r", "",
		"\n", "",
		"(", "",
		")", "",
		`"`, "",
	)
	return replacer.Replace(predicate)
}

// lifecycleAuditSlotTerminalPredicateExact accepts only the two equivalent
// catalog renderings of the migration's partial unique predicate. A substring
// check is not sufficient: one-sided and broadened predicates would silently
// weaken the one-terminal-per-attempt invariant.
func lifecycleAuditSlotTerminalPredicateExact(dbType, predicate string) bool {
	normalized := normalizeMigrationPredicate(predicate)
	switch dbType {
	case "sqlite":
		return normalized == "statusin'deleted','already_absent'" ||
			normalized == "statusin'already_absent','deleted'"
	case "postgres":
		return normalized == "status=anyarray['deleted','already_absent']" ||
			normalized == "status=anyarray['already_absent','deleted']"
	default:
		return false
	}
}

func validatePlainTextContentChecks(db *sql.DB, dbType string) error {
	switch dbType {
	case "sqlite":
		var definition string
		if err := db.QueryRow(
			"SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'backup_asset_delivery_grants'",
		).Scan(&definition); err != nil {
			return errors.New("catalog_query_failed")
		}
		definition = strings.ToLower(definition)
		for _, fragment := range plainTextContentSQLiteCheckFragments {
			if !strings.Contains(definition, fragment) {
				return errors.New("missing_plain_text_content_constraint")
			}
		}
	case "postgres":
		for constraint, fragments := range plainTextContentPostgresConstraintFragments {
			definition, err := migrationConstraintDefinition(db, "backup_asset_delivery_grants", constraint)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return errors.New("missing_plain_text_content_constraint")
				}
				return errors.New("catalog_query_failed")
			}
			definition = strings.ToLower(definition)
			for _, fragment := range fragments {
				if !strings.Contains(definition, fragment) {
					return errors.New("missing_plain_text_content_constraint")
				}
			}
		}
	default:
		return errors.New("catalog_query_failed")
	}
	return nil
}

func migrationSchemaDriftError(version int64, reason string) error {
	return fmt.Errorf("%w (version=%d, reason=%s); restore a verified backup or perform an audited offline repair", ErrMigrationSchemaDrift, version, reason)
}

type migrationCheckDefinition struct {
	expression string
	validated  bool
}

func migrationTableCheckDefinitions(db *sql.DB, dbType, table string) ([]migrationCheckDefinition, error) {
	switch dbType {
	case "sqlite":
		var definition string
		if err := db.QueryRow(
			"SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?",
			table,
		).Scan(&definition); err != nil {
			return nil, err
		}
		expressions := migrationExtractCheckExpressions(definition)
		checks := make([]migrationCheckDefinition, 0, len(expressions))
		for _, expression := range expressions {
			checks = append(checks, migrationCheckDefinition{expression: expression, validated: true})
		}
		return checks, nil
	case "postgres":
		rows, err := db.Query(`
			SELECT pg_catalog.pg_get_constraintdef(constraint_row.oid),
			       constraint_row.convalidated
			FROM pg_catalog.pg_constraint AS constraint_row
			JOIN pg_catalog.pg_class AS relation ON relation.oid = constraint_row.conrelid
			JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
			WHERE namespace.nspname = current_schema()
			  AND relation.relname = $1
			  AND constraint_row.contype = 'c'
			ORDER BY constraint_row.conname, constraint_row.oid`, table)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var checks []migrationCheckDefinition
		for rows.Next() {
			var definition string
			var validated bool
			if err := rows.Scan(&definition, &validated); err != nil {
				return nil, err
			}
			expressions := migrationExtractCheckExpressions(definition)
			if len(expressions) != 1 {
				return nil, errors.New("invalid_check_definition")
			}
			checks = append(checks, migrationCheckDefinition{
				expression: expressions[0],
				validated:  validated,
			})
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return checks, nil
	default:
		return nil, fmt.Errorf("unsupported database type")
	}
}

func migrationExtractCheckExpressions(definition string) []string {
	var expressions []string
	for index := 0; index < len(definition); {
		checkAt := migrationCheckKeywordIndex(definition, index)
		if checkAt < 0 {
			break
		}
		open := checkAt + len("check")
		for open < len(definition) {
			switch definition[open] {
			case ' ', '\t', '\r', '\n':
				open++
			default:
				goto checkOpen
			}
		}
	checkOpen:
		if open >= len(definition) || definition[open] != '(' {
			index = checkAt + len("check")
			continue
		}
		close, ok := migrationMatchingParenthesis(definition, open)
		if !ok {
			break
		}
		expressions = append(expressions, definition[open+1:close])
		index = close + 1
	}
	return expressions
}

func migrationCheckKeywordIndex(definition string, start int) int {
	inSingleQuote := false
	inDoubleQuote := false
	for index := start; index+len("check") <= len(definition); index++ {
		character := definition[index]
		if inSingleQuote {
			if character == '\'' {
				if index+1 < len(definition) && definition[index+1] == '\'' {
					index++
				} else {
					inSingleQuote = false
				}
			}
			continue
		}
		if inDoubleQuote {
			if character == '"' {
				if index+1 < len(definition) && definition[index+1] == '"' {
					index++
				} else {
					inDoubleQuote = false
				}
			}
			continue
		}
		if character == '\'' {
			inSingleQuote = true
			continue
		}
		if character == '"' {
			inDoubleQuote = true
			continue
		}
		if !strings.EqualFold(definition[index:index+len("check")], "check") ||
			(index > 0 && migrationSQLWordCharacter(definition[index-1])) ||
			(index+len("check") < len(definition) && migrationSQLWordCharacter(definition[index+len("check")])) {
			continue
		}
		return index
	}
	return -1
}

func migrationMatchingParenthesis(definition string, open int) (int, bool) {
	depth := 0
	inSingleQuote := false
	inDoubleQuote := false
	for index := open; index < len(definition); index++ {
		character := definition[index]
		if inSingleQuote {
			if character == '\'' {
				if index+1 < len(definition) && definition[index+1] == '\'' {
					index++
				} else {
					inSingleQuote = false
				}
			}
			continue
		}
		if inDoubleQuote {
			if character == '"' {
				if index+1 < len(definition) && definition[index+1] == '"' {
					index++
				} else {
					inDoubleQuote = false
				}
			}
			continue
		}
		switch character {
		case '\'':
			inSingleQuote = true
		case '"':
			inDoubleQuote = true
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return index, true
			}
		}
	}
	return -1, false
}

func migrationForeignKeyCount(db *sql.DB, dbType, table string) (int, error) {
	switch dbType {
	case "sqlite":
		rows, err := db.Query("PRAGMA foreign_key_list('" + table + "')")
		if err != nil {
			return 0, err
		}
		defer func() { _ = rows.Close() }()
		seen := make(map[int]struct{})
		for rows.Next() {
			var id, seq int
			var target, from, to, onUpdate, onDelete, match string
			if err := rows.Scan(&id, &seq, &target, &from, &to, &onUpdate, &onDelete, &match); err != nil {
				return 0, err
			}
			seen[id] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			return 0, err
		}
		return len(seen), nil
	case "postgres":
		var count int
		err := db.QueryRow(`
			SELECT COUNT(*)
			FROM pg_catalog.pg_constraint AS constraint_row
			JOIN pg_catalog.pg_class AS relation ON relation.oid = constraint_row.conrelid
			JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
			WHERE namespace.nspname = current_schema()
			  AND relation.relname = $1
			  AND constraint_row.contype = 'f'`, table).Scan(&count)
		return count, err
	default:
		return 0, fmt.Errorf("unsupported database type")
	}
}

func migrationForeignKeyExists(db *sql.DB, dbType, table, column, targetTable string) (bool, error) {
	switch dbType {
	case "sqlite":
		rows, err := db.Query("PRAGMA foreign_key_list('" + table + "')")
		if err != nil {
			return false, err
		}
		defer func() { _ = rows.Close() }()
		mappingCount := 0
		valid := true
		for rows.Next() {
			var id, seq int
			var target, from, to, onUpdate, onDelete, match string
			if err := rows.Scan(&id, &seq, &target, &from, &to, &onUpdate, &onDelete, &match); err != nil {
				return false, err
			}
			mappingCount++
			if seq != 0 ||
				from != column ||
				target != targetTable ||
				to != "id" ||
				!strings.EqualFold(onUpdate, "NO ACTION") ||
				!strings.EqualFold(onDelete, "RESTRICT") ||
				!strings.EqualFold(match, "NONE") {
				valid = false
			}
		}
		if err := rows.Err(); err != nil {
			return false, err
		}
		return mappingCount == 1 && valid, nil
	case "postgres":
		var count int
		err := db.QueryRow(`
			SELECT COUNT(*)
			FROM pg_catalog.pg_constraint AS constraint_row
			JOIN pg_catalog.pg_class AS relation
			  ON relation.oid = constraint_row.conrelid
			JOIN pg_catalog.pg_namespace AS namespace
			  ON namespace.oid = relation.relnamespace
			JOIN pg_catalog.pg_class AS target_relation
			  ON target_relation.oid = constraint_row.confrelid
			JOIN pg_catalog.pg_namespace AS target_namespace
			  ON target_namespace.oid = target_relation.relnamespace
			JOIN LATERAL unnest(constraint_row.conkey) WITH ORDINALITY
			  AS local_key(attnum, ordinal) ON TRUE
			JOIN LATERAL unnest(constraint_row.confkey) WITH ORDINALITY
			  AS target_key(attnum, ordinal)
			  ON target_key.ordinal = local_key.ordinal
			JOIN pg_catalog.pg_attribute AS local_attribute
			  ON local_attribute.attrelid = relation.oid
			 AND local_attribute.attnum = local_key.attnum
			JOIN pg_catalog.pg_attribute AS target_attribute
			  ON target_attribute.attrelid = target_relation.oid
			 AND target_attribute.attnum = target_key.attnum
			WHERE namespace.nspname = current_schema()
			  AND relation.relname = $1
			  AND target_namespace.nspname = current_schema()
			  AND target_relation.relname = $3
			  AND constraint_row.contype = 'f'
			  AND array_length(constraint_row.conkey, 1) = 1
			  AND array_length(constraint_row.confkey, 1) = 1
			  AND local_attribute.attname = $2
			  AND target_attribute.attname = 'id'
			  AND constraint_row.convalidated
			  AND constraint_row.confdeltype = 'r'
			  AND constraint_row.confupdtype = 'a'
			  AND constraint_row.confmatchtype = 's'
			  AND NOT constraint_row.condeferrable
			  AND NOT constraint_row.condeferred`, table, column, targetTable).Scan(&count)
		return count == 1, err
	default:
		return false, fmt.Errorf("unsupported database type")
	}
}

func migrationColumnExists(db *sql.DB, dbType, table, column string) (bool, error) {
	var count int
	var err error
	switch dbType {
	case "sqlite":
		err = db.QueryRow("SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?", table, column).Scan(&count)
	case "postgres":
		err = db.QueryRow(`
			SELECT COUNT(*)
			FROM pg_catalog.pg_attribute
			WHERE attrelid = pg_catalog.to_regclass($1)
			  AND attname = $2
			  AND NOT attisdropped`, table, column).Scan(&count)
	default:
		return false, fmt.Errorf("unsupported database type")
	}
	return count == 1, err
}
func migrationColumnCount(db *sql.DB, dbType, table string) (int, error) {
	switch dbType {
	case "sqlite":
		var count int
		err := db.QueryRow("SELECT COUNT(*) FROM pragma_table_info(?)", table).Scan(&count)
		return count, err
	case "postgres":
		var count int
		err := db.QueryRow(`
			SELECT COUNT(*)
			FROM pg_catalog.pg_attribute
			WHERE attrelid = pg_catalog.to_regclass($1)
			  AND attnum > 0
			  AND NOT attisdropped`, table).Scan(&count)
		return count, err
	default:
		return 0, fmt.Errorf("unsupported database type")
	}
}

func migrationPrimaryKeyColumns(db *sql.DB, dbType, table string) ([]string, error) {
	var (
		rows *sql.Rows
		err  error
	)
	switch dbType {
	case "sqlite":
		rows, err = db.Query(`SELECT name FROM pragma_table_info(?) WHERE pk > 0 ORDER BY pk`, table)
	case "postgres":
		rows, err = db.Query(`
			SELECT attribute.attname
			FROM pg_catalog.pg_index AS index_row
			JOIN pg_catalog.pg_class AS relation ON relation.oid = index_row.indrelid
			JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = relation.relnamespace
			JOIN LATERAL unnest(index_row.indkey::smallint[]) WITH ORDINALITY
			  AS primary_key(attnum, ordinal)
			  ON primary_key.ordinal <= index_row.indnkeyatts
			JOIN pg_catalog.pg_attribute AS attribute
			  ON attribute.attrelid = index_row.indrelid
			 AND attribute.attnum = primary_key.attnum
			WHERE namespace.nspname = current_schema()
			  AND relation.relname = $1
			  AND index_row.indisprimary
			ORDER BY primary_key.ordinal`, table)
	default:
		return nil, fmt.Errorf("unsupported database type")
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var columns []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			return nil, err
		}
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return columns, nil
}

func migrationColumnContractOf(db *sql.DB, dbType, table, column string) (migrationColumnContract, error) {
	var contract migrationColumnContract
	var defaultSQL sql.NullString
	switch dbType {
	case "sqlite":
		var notNull int
		err := db.QueryRow(
			`SELECT type, "notnull", dflt_value FROM pragma_table_info(?) WHERE name = ?`,
			table,
			column,
		).Scan(&contract.dataType, &notNull, &defaultSQL)
		contract.notNull = notNull == 1
		if err != nil {
			return migrationColumnContract{}, err
		}
	case "postgres":
		var nullable string
		err := db.QueryRow(`
			SELECT data_type,
			       COALESCE(character_maximum_length, 0),
			       is_nullable,
			       column_default
			FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = $1
			  AND column_name = $2`, table, column).Scan(
			&contract.dataType,
			&contract.maxLength,
			&nullable,
			&defaultSQL,
		)
		contract.notNull = nullable == "NO"
		if err != nil {
			return migrationColumnContract{}, err
		}
	default:
		return migrationColumnContract{}, fmt.Errorf("unsupported database type")
	}
	contract.dataType = strings.ToLower(contract.dataType)
	if defaultSQL.Valid {
		contract.defaultSQL = defaultSQL.String
	}
	return contract, nil
}

func migrationIndexContractOf(db *sql.DB, dbType, table, index string) (migrationIndexContract, error) {
	var contract migrationIndexContract
	switch dbType {
	case "sqlite":
		contract.valid = true
		contract.ready = true
		contract.live = true
		var unique int
		var partial int
		if err := db.QueryRow(
			`SELECT "unique", partial FROM pragma_index_list(?) WHERE name = ?`,
			table,
			index,
		).Scan(&unique, &partial); err != nil {
			return migrationIndexContract{}, err
		}
		contract.unique = unique == 1
		var definition string
		if err := db.QueryRow(
			`SELECT sql FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND name = ?`,
			table,
			index,
		).Scan(&definition); err != nil {
			return migrationIndexContract{}, err
		}
		if partial == 1 {
			whereOffset := strings.Index(strings.ToLower(definition), "where")
			if whereOffset < 0 {
				return migrationIndexContract{}, errors.New("partial index has no predicate")
			}
			contract.predicate = definition[whereOffset+len("where"):]
		}
	case "postgres":
		if err := db.QueryRow(`
			SELECT index_row.indisunique,
			       index_row.indisvalid,
			       index_row.indisready,
			       index_row.indislive,
			       COALESCE(pg_catalog.pg_get_expr(index_row.indpred, index_row.indrelid), '')
			FROM pg_catalog.pg_index AS index_row
			JOIN pg_catalog.pg_class AS index_relation ON index_relation.oid = index_row.indexrelid
			WHERE index_row.indrelid = pg_catalog.to_regclass($1)
			  AND index_relation.relname = $2`, table, index).Scan(
			&contract.unique,
			&contract.valid,
			&contract.ready,
			&contract.live,
			&contract.predicate,
		); err != nil {
			return migrationIndexContract{}, err
		}
	default:
		return migrationIndexContract{}, fmt.Errorf("unsupported database type")
	}

	columns, err := migrationIndexColumns(db, dbType, table, index)
	if err != nil {
		return migrationIndexContract{}, err
	}
	contract.columns = columns
	return contract, nil
}

func migrationIndexColumns(db *sql.DB, dbType, table, index string) ([]string, error) {
	var (
		rows *sql.Rows
		err  error
	)
	switch dbType {
	case "sqlite":
		rows, err = db.Query(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, index)
	case "postgres":
		rows, err = db.Query(`
			SELECT attribute.attname
			FROM pg_catalog.pg_index AS index_row
			JOIN pg_catalog.pg_class AS index_relation ON index_relation.oid = index_row.indexrelid
			JOIN LATERAL unnest(index_row.indkey::smallint[]) WITH ORDINALITY
			  AS index_key(attnum, ordinal) ON index_key.ordinal <= index_row.indnkeyatts
			JOIN pg_catalog.pg_attribute AS attribute
			  ON attribute.attrelid = index_row.indrelid
			 AND attribute.attnum = index_key.attnum
			WHERE index_row.indrelid = pg_catalog.to_regclass($1)
			  AND index_relation.relname = $2
			ORDER BY index_key.ordinal`, table, index)
	default:
		return nil, fmt.Errorf("unsupported database type")
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var columns []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			return nil, err
		}
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return columns, nil
}

func migrationRelationExists(db *sql.DB, dbType, name, kind string) (bool, error) {
	var count int
	var err error
	switch dbType {
	case "sqlite":
		err = db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?", kind, name).Scan(&count)
	case "postgres":
		var expectedKind string
		switch kind {
		case "table":
			expectedKind = "r"
		case "index":
			expectedKind = "i"
		default:
			return false, fmt.Errorf("unsupported relation kind")
		}
		err = db.QueryRow(`
			SELECT COUNT(*)
			FROM pg_catalog.pg_class
			WHERE oid = pg_catalog.to_regclass($1)
			  AND relkind = $2`, name, expectedKind).Scan(&count)
	default:
		return false, fmt.Errorf("unsupported database type")
	}
	return count == 1, err
}

func migrationCatalogIdentifier(dbType, name string) string {
	// PostgreSQL silently truncates unquoted identifiers to NAMEDATALEN-1
	// bytes. Catalog lookups must use the stored name for the few migration
	// objects whose declarative names exceed that limit.
	if dbType == "postgres" && len(name) > 63 {
		return name[:63]
	}
	return name
}

func migrationTriggerExists(db *sql.DB, dbType, table, trigger string) (bool, error) {
	var count int
	var err error
	trigger = migrationCatalogIdentifier(dbType, trigger)
	switch dbType {
	case "sqlite":
		err = db.QueryRow(
			"SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND tbl_name = ? AND name = ?",
			table,
			trigger,
		).Scan(&count)
	case "postgres":
		err = db.QueryRow(`
			SELECT COUNT(*)
			FROM pg_catalog.pg_trigger
			WHERE tgrelid = pg_catalog.to_regclass($1)
			  AND tgname = $2
			  AND NOT tgisinternal`, table, trigger).Scan(&count)
	default:
		return false, fmt.Errorf("unsupported database type")
	}
	return count == 1, err
}

func migrationTriggerEnabled(db *sql.DB, dbType, table, trigger string) (bool, error) {
	if dbType != "postgres" {
		if dbType == "sqlite" {
			return true, nil
		}
		return false, fmt.Errorf("unsupported database type")
	}
	trigger = migrationCatalogIdentifier(dbType, trigger)
	var enabled string
	err := db.QueryRow(`
		SELECT tgenabled
		FROM pg_catalog.pg_trigger
		WHERE tgrelid = pg_catalog.to_regclass($1)
		  AND tgname = $2
		  AND NOT tgisinternal`, table, trigger).Scan(&enabled)
	return enabled == "O", err
}

func migrationTriggerDefinition(db *sql.DB, dbType, table, trigger string) (string, error) {
	var definition string
	var err error
	trigger = migrationCatalogIdentifier(dbType, trigger)
	switch dbType {
	case "sqlite":
		err = db.QueryRow(
			"SELECT sql FROM sqlite_master WHERE type = 'trigger' AND tbl_name = ? AND name = ?",
			table,
			trigger,
		).Scan(&definition)
	case "postgres":
		err = db.QueryRow(`
			SELECT pg_catalog.pg_get_triggerdef(oid)
			FROM pg_catalog.pg_trigger
			WHERE tgrelid = pg_catalog.to_regclass($1)
			  AND tgname = $2
			  AND NOT tgisinternal`, table, trigger).Scan(&definition)
	default:
		return "", fmt.Errorf("unsupported database type")
	}
	return definition, err
}

func migrationTriggerFunctionDefinition(db *sql.DB, table, trigger string) (string, error) {
	var definition string
	trigger = migrationCatalogIdentifier("postgres", trigger)
	err := db.QueryRow(`
		SELECT pg_catalog.pg_get_functiondef(t.tgfoid)
		FROM pg_catalog.pg_trigger AS t
		WHERE t.tgrelid = pg_catalog.to_regclass($1)
		  AND t.tgname = $2
		  AND NOT t.tgisinternal`, table, trigger).Scan(&definition)
	return definition, err
}

func migrationConstraintExists(db *sql.DB, table, constraint string) (bool, error) {
	var count int
	err := db.QueryRow(`
		SELECT COUNT(*)
		FROM pg_catalog.pg_constraint
		WHERE conrelid = pg_catalog.to_regclass($1)
		  AND conname = $2`, table, constraint).Scan(&count)
	return count == 1, err
}

func migrationConstraintDefinition(db *sql.DB, table, constraint string) (string, error) {
	var definition string
	err := db.QueryRow(`
		SELECT pg_catalog.pg_get_constraintdef(oid)
		FROM pg_catalog.pg_constraint
		WHERE conrelid = pg_catalog.to_regclass($1)
		  AND conname = $2`, table, constraint).Scan(&definition)
	return definition, err
}
func validateTaskCronOverrideSchema(db *sql.DB, dbType string) error {
	const table = "tasks"
	cronOverride, err := migrationColumnContractOf(db, dbType, table, "cron_override")
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_task_cron_override_column")
		}
		return errors.New("catalog_query_failed")
	}

	wantType := "integer"
	wantDefault := "0"
	if dbType == "postgres" {
		wantType = "boolean"
		wantDefault = "false"
	}
	if cronOverride.dataType != wantType ||
		!cronOverride.notNull ||
		normalizeMigrationSQLToken(cronOverride.defaultSQL) != normalizeMigrationSQLToken(wantDefault) {
		return errors.New("invalid_task_cron_override_column")
	}

	definition, err := migrationTriggerDefinition(db, dbType, "schema_migrations", taskCronOverrideDowngradeAdmissionTrigger)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("missing_task_cron_override_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if dbType == "sqlite" {
		if !containsMigrationFragments(normalizeMigrationDefinition(definition), []string{
			"before insert on schema_migrations",
			"new.version < 88",
			"exists (select 1 from tasks where cron_override <> 0)",
			"select raise(abort",
			"000088 downgrade blocked: task cron override provenance exists",
		}) {
			return errors.New("invalid_task_cron_override_admission_trigger")
		}
		return nil
	}

	enabled, err := migrationTriggerEnabled(db, dbType, "schema_migrations", taskCronOverrideDowngradeAdmissionTrigger)
	if err != nil {
		return errors.New("catalog_query_failed")
	}
	if !enabled || !containsMigrationFragments(normalizeMigrationDefinition(definition), []string{
		"before insert on", "schema_migrations",
		"execute function task_cron_override_downgrade_admission()",
	}) {
		return errors.New("invalid_task_cron_override_admission_trigger")
	}
	functionDefinition, err := migrationTriggerFunctionDefinition(db, "schema_migrations", taskCronOverrideDowngradeAdmissionTrigger)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("invalid_task_cron_override_admission_trigger")
		}
		return errors.New("catalog_query_failed")
	}
	if !containsMigrationFragments(normalizeMigrationDefinition(functionDefinition), []string{
		"returns trigger",
		"if new.version < 88",
		"exists (select 1 from tasks where cron_override)",
		"raise exception '000088 downgrade blocked: task cron override provenance exists'",
		"return new",
	}) {
		return errors.New("invalid_task_cron_override_admission_trigger")
	}
	return nil
}
