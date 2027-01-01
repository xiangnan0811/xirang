package recovery

import (
	"context"
	"strconv"
	"strings"
	"time"

	"xirang/backend/internal/backupasset/recoverytarget"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"

	"golang.org/x/crypto/ssh"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// guidedCredentialCandidate is private to the guided create and exact-plan
// paths. Its SSH methods come from the same locked snapshot as its revisions.
type guidedCredentialCandidate struct {
	node              model.Node                   `json:"-"`
	auth              []ssh.AuthMethod             `json:"-"`
	credential        sshutil.ResolvedCredential   `json:"-"`
	db                *gorm.DB                     `json:"-"`
	revisions         RecoveryNodeRevisionSnapshot `json:"-"`
	purpose           TargetPurpose
	planID            string
	rootRevision      string
	rootLocatorDigest string
	parentIdentity    recoverytarget.Identity
}

func (guidedCredentialCandidate) String() string   { return "[guided credential candidate]" }
func (guidedCredentialCandidate) GoString() string { return "[guided credential candidate]" }

// captureGuidedCredentialCandidateTx is used only for read-only guided create
// observation before a plan exists. Commit revalidates the candidate under lock.
func captureGuidedCredentialCandidateTx(ctx context.Context, tx *gorm.DB, nodeID uint, purpose TargetPurpose, now time.Time) (guidedCredentialCandidate, error) {
	if purpose != TargetPurposePreflight {
		return guidedCredentialCandidate{}, ErrRecoveryTargetUnavailable
	}
	return captureGuidedCredentialSnapshotTx(ctx, tx, nodeID, purpose, now)
}

// capturePersistedGuidedCredentialTx accepts only a plan with a verified scoped
// guided companion. A node ID or root ID alone never grants this credential path.
func capturePersistedGuidedCredentialTx(ctx context.Context, tx *gorm.DB, planID string, nodeID uint, purpose TargetPurpose, now time.Time) (guidedCredentialCandidate, error) {
	if ctx == nil || tx == nil || !validOpaqueID(planID) || nodeID == 0 || !validRecoveryTargetPurpose(purpose) {
		return guidedCredentialCandidate{}, ErrRecoveryTargetUnavailable
	}
	var plan model.BackupAssetRecoveryPlan
	loaded := tx.WithContext(ctx).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Where("id = ?", planID).Limit(1).Find(&plan)
	if loaded.Error == nil && loaded.RowsAffected == 1 && plan.ID == planID && plan.DatabaseTargetNodeID == nodeID && nodeID != plan.TargetNodeID {
		split, err := readSplitTarget(ctx, tx, planID, nodeID)
		if err != nil {
			return guidedCredentialCandidate{}, err
		}
		return split.Y.credential(ctx, tx, planID, purpose, now)
	}
	if loaded.Error != nil || loaded.RowsAffected != 1 || plan.ID != planID || plan.TargetNodeID != nodeID {
		return guidedCredentialCandidate{}, recoveryTargetUnavailableForContext(ctx)
	}
	target, valid, err := loadGuidedTargetTx(ctx, tx, plan)
	if err != nil || !valid {
		return guidedCredentialCandidate{}, recoveryTargetUnavailableForContext(ctx)
	}
	candidate, err := captureGuidedCredentialSnapshotTx(ctx, tx, nodeID, purpose, now)
	if err != nil {
		return guidedCredentialCandidate{}, err
	}
	if candidate.revisions.NodeRevision != plan.TargetBaseRevision || candidate.revisions.CredentialRevision != plan.CredentialScopeRevision {
		return guidedCredentialCandidate{}, ErrRecoveryTargetChanged
	}
	if purpose == TargetPurposeCleanup && plan.DatabaseTargetNodeID != 0 {
		frozen, err := splitCleanupXRegistryTx(tx, plan)
		if err != nil || checkSplitCleanupXRegistryTx(ctx, tx, plan, frozen) != nil {
			return guidedCredentialCandidate{}, ErrRecoveryTargetChanged
		}
	}
	candidate.planID = planID
	candidate.rootRevision = plan.RootRevision
	candidate.rootLocatorDigest = plan.RootLocatorDigest
	candidate.parentIdentity = recoverytarget.Identity{Device: target.ParentDevice, Inode: target.ParentInode, MountID: target.ParentMountID}
	return candidate, nil
}

func (candidate guidedCredentialCandidate) revalidateTx(ctx context.Context, tx *gorm.DB, now time.Time) error {
	var current guidedCredentialCandidate
	var err error
	if candidate.planID != "" {
		current, err = capturePersistedGuidedCredentialTx(ctx, tx, candidate.planID, candidate.node.ID, candidate.purpose, now)
	} else {
		current, err = captureGuidedCredentialCandidateTx(ctx, tx, candidate.node.ID, candidate.purpose, now)
	}
	if err != nil {
		return err
	}
	if current.revisions != candidate.revisions || current.rootRevision != candidate.rootRevision ||
		current.rootLocatorDigest != candidate.rootLocatorDigest || current.parentIdentity != candidate.parentIdentity {
		return ErrRecoveryTargetChanged
	}
	return nil
}

func captureGuidedCredentialSnapshotTx(ctx context.Context, tx *gorm.DB, nodeID uint, purpose TargetPurpose, now time.Time) (guidedCredentialCandidate, error) {
	if ctx == nil || tx == nil || nodeID == 0 || now.IsZero() || !validRecoveryTargetPurpose(purpose) {
		return guidedCredentialCandidate{}, ErrRecoveryTargetUnavailable
	}
	if err := ctx.Err(); err != nil {
		return guidedCredentialCandidate{}, err
	}
	var node model.Node
	loaded := tx.WithContext(ctx).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Where("id = ?", nodeID).Limit(1).Find(&node)
	if loaded.Error != nil || loaded.RowsAffected != 1 || node.ID != nodeID || node.Archived || strings.TrimSpace(node.Host) == "" || strings.TrimSpace(node.Username) == "" {
		return guidedCredentialCandidate{}, recoveryTargetUnavailableForContext(ctx)
	}
	// Read the stored encrypted field without the model's decryption hook. This
	// binds secret changes without putting the secret itself in the revision.
	var storedNode struct {
		Password, PrivateKey string
	}
	loaded = tx.WithContext(ctx).Table("nodes").Select("password", "private_key").Where("id = ?", nodeID).Limit(1).Find(&storedNode)
	if loaded.Error != nil || loaded.RowsAffected != 1 {
		return guidedCredentialCandidate{}, recoveryTargetUnavailableForContext(ctx)
	}
	credentialParts := []string{node.AuthType}
	switch node.AuthType {
	case "password":
		credentialParts = append(credentialParts, storedNode.Password)
	case "key":
		if node.SSHKeyID != nil {
			if *node.SSHKeyID == 0 {
				return guidedCredentialCandidate{}, ErrRecoveryTargetUnavailable
			}
			var key model.SSHKey
			loaded = tx.WithContext(ctx).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Where("id = ?", *node.SSHKeyID).Limit(1).Find(&key)
			if loaded.Error != nil || loaded.RowsAffected != 1 || key.ID != *node.SSHKeyID || (key.ExpiresAt != nil && !key.ExpiresAt.After(now)) || sshutil.ValidateSSHKeyScope(key, node, string(purpose)) != nil {
				return guidedCredentialCandidate{}, recoveryTargetUnavailableForContext(ctx)
			}
			for _, required := range []string{sshutil.PurposeRecoveryPreflight, sshutil.PurposeRecoveryWrite, sshutil.PurposeRecoveryVerify, sshutil.PurposeRecoveryCleanup} {
				if sshutil.ValidateSSHKeyScope(key, node, required) != nil {
					return guidedCredentialCandidate{}, recoveryTargetUnavailableForContext(ctx)
				}
			}
			var storedKey struct {
				PrivateKey string
			}
			loaded = tx.WithContext(ctx).Table("ssh_keys").Select("private_key").Where("id = ?", key.ID).Limit(1).Find(&storedKey)
			if loaded.Error != nil || loaded.RowsAffected != 1 {
				return guidedCredentialCandidate{}, recoveryTargetUnavailableForContext(ctx)
			}
			node.SSHKey = &key
			credentialParts = append(credentialParts, strconv.FormatUint(uint64(key.ID), 10), storedKey.PrivateKey, key.Username, key.KeyType, key.Fingerprint, strconv.FormatBool(key.Disabled), authorizationIntentTimePointer(key.ExpiresAt), key.AllowedPurposes, key.AllowedNodeIDs, key.AllowedNodeTags)
		} else {
			credentialParts = append(credentialParts, storedNode.PrivateKey)
		}
	default:
		return guidedCredentialCandidate{}, ErrRecoveryTargetUnavailable
	}
	// The preloaded key is the locked key above; nil DB prevents a second read
	// or a last_used_at write in read-only preparation.
	auth, credential, err := sshutil.BuildSSHAuthForPurpose(node, nil, string(purpose))
	if err != nil || len(auth) == 0 {
		return guidedCredentialCandidate{}, ErrRecoveryTargetUnavailable
	}
	keyID := ""
	if node.SSHKeyID != nil {
		keyID = strconv.FormatUint(uint64(*node.SSHKeyID), 10)
	}
	// Keep only a fresh root connection for post-transaction audit and accounting.
	// A transaction's Statement.ConnPool is never retained in the candidate.
	db := tx.Session(&gorm.Session{NewDB: true, Context: context.Background()})
	db.Statement.ConnPool = tx.ConnPool
	return guidedCredentialCandidate{
		node: node, auth: auth, credential: credential, db: db, purpose: purpose,
		revisions: RecoveryNodeRevisionSnapshot{
			NodeRevision:       framedDigest("xirang/recovery/guided-node-revision/v1", strconv.FormatUint(uint64(node.ID), 10), node.Host, strconv.Itoa(node.Port), node.Username, node.AuthType, keyID, node.Tags, node.BasePath, node.BackupDir, strconv.FormatBool(node.Archived)),
			CredentialRevision: framedDigest("xirang/recovery/guided-credential-revision/v1", credentialParts...),
		},
	}, nil
}

func dialGuidedCredential(ctx context.Context, candidate guidedCredentialCandidate, callback ssh.HostKeyCallback) (*ssh.Client, error) {
	return sshutil.NewNodeDialer(candidate.db).DialWithPreparedAuthObserved(ctx, candidate.node, string(candidate.purpose), sshutil.DialAuditContext{}, candidate.auth, candidate.credential, callback,
		func(elapsed time.Duration, err error) { guidedSSHObservation(ctx, elapsed, err) })
}
