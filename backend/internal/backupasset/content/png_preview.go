package content

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"hash"
	"io"
	"net/http"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/model"
)

var errPNGSourceChanged = errors.Join(ErrContentNotFound, errors.New("PNG source changed"))

// SetPNGDeliveryCheck installs the runtime's current-byte and artifact check.
func (broker *Broker) SetPNGDeliveryCheck(check func(context.Context, AuthorizedAsset, [32]byte) (string, error)) {
	if broker == nil {
		return
	}
	broker.mu.Lock()
	broker.pngDeliveryCheck = check
	broker.mu.Unlock()
}

func (broker *Broker) checkPNGDelivery(ctx context.Context, asset AuthorizedAsset, digest [32]byte) (string, error) {
	broker.mu.Lock()
	check := broker.pngDeliveryCheck
	broker.mu.Unlock()
	if check == nil {
		return "", ErrContentSourceUnavailable
	}
	id, err := check(ctx, asset, digest)
	if err != nil || backupasset.ValidateOpaqueID(id) != nil {
		return "", ErrContentSourceUnavailable
	}
	return id, nil
}

// PNGSourceDigest accepts only a complete native GET under a live grant for
// this exact asset and authenticated session. Never infer type by filename.
func (broker *Broker) PNGSourceDigest(ctx context.Context, actor DeliveryActor, session DeliverySession, asset AuthorizedAsset) ([32]byte, error) {
	return broker.pngReceipt(ctx, actor, session, asset, true)
}

// PNGReceipt is for state and interest lookups only. It rechecks the live
// authorization without turning polling into repeated full provider reads.
func (broker *Broker) PNGReceipt(ctx context.Context, actor DeliveryActor, session DeliverySession, asset AuthorizedAsset) ([32]byte, error) {
	return broker.pngReceipt(ctx, actor, session, asset, false)
}

func (broker *Broker) pngReceipt(ctx context.Context, actor DeliveryActor, session DeliverySession, asset AuthorizedAsset, verifySource bool) ([32]byte, error) {
	if broker == nil || broker.isClosed() || !asset.MutableRsync || asset.Provider != backupasset.ProviderRsync || asset.MediaType != "" ||
		!validAuthorizedAsset(asset, asset.Ref) || actor.UserID == 0 || actor.UserID != session.UserID || actor.Role != session.Role ||
		(actor.Role != "admin" && actor.Role != "operator") || !session.ExpiresAt.After(broker.now().UTC()) {
		return [32]byte{}, ErrContentNotFound
	}
	ctx = nonNilContext(ctx)
	if enabled, err := broker.featureEnabled(ctx); err != nil || !enabled || broker.session.Validate(ctx, session) != nil ||
		broker.authorize.Reauthorize(ctx, actor, asset, DeliveryPreview) != nil {
		return [32]byte{}, ErrContentNotFound
	}
	var grants []model.BackupAssetDeliveryGrant
	result := broker.db.WithContext(ctx).Where(
		"owner_user_id = ? AND session_jti = ? AND recovery_point_id = ? AND catalog_generation_id = ? AND entry_id = ? AND state = ? AND action = ? AND renderer = ? AND profile = ?",
		actor.UserID, session.JTI, asset.Ref.RecoveryPointID, asset.CatalogGenerationID, asset.Ref.EntryID,
		DeliveryActive, DeliveryPreview, RendererSafeRaster, ProfileRasterV1,
	).Order("created_at DESC, id DESC").Find(&grants)
	if result.Error != nil {
		return [32]byte{}, ErrContentNotFound
	}
	for _, grant := range grants {
		if !validGatewayGrant(grant, grant.DeliveryID, broker.now().UTC()) || grant.DetectedMediaType != "image/png" ||
			grant.SessionRole != session.Role || grant.SessionTokenVersion != session.TokenVersion || !grant.SessionExpiresAt.Equal(session.ExpiresAt) {
			continue
		}
		broker.mu.Lock()
		original, found := broker.assets[grant.ID]
		_, derived := broker.derivedBindings[grant.ID]
		lease := broker.leases[grant.ID]
		digest, hasDigest := broker.pngDigests[grant.ID]
		broker.mu.Unlock()
		if !hasDigest {
			continue
		}
		if !found || derived || !sameDerivedSourceAsset(original, asset) || original.MutableRsync != asset.MutableRsync ||
			original.Path != asset.Path || original.Name != asset.Name || original.SearchClassification != asset.SearchClassification ||
			original.SearchClassificationRevision != asset.SearchClassificationRevision || !sameContentTime(original.ModifiedAt, asset.ModifiedAt) ||
			!authorizedAssetMatchesGrant(asset, grant, DerivedRepresentation{}, false) || lease == nil {
			continue
		}
		binding := lease.Binding()
		if binding.LeaseID != grant.LeaseID || binding.AttemptID != grant.LeaseAttemptID || binding.FenceTokenHash != grant.LeaseFenceTokenHash || lease.Validate(ctx) != nil {
			continue
		}
		if !verifySource {
			return digest, nil
		}
		current, prefix, _, readErr := broker.readPNGSource(ctx, asset)
		if readErr == nil && current == digest && broker.pngClassificationMatches(ctx, asset, grant, prefix) {
			zeroBytes(prefix)
			return digest, nil
		}
		zeroBytes(prefix)
		// Never step back to an older observation after a source change.
		break
	}
	return [32]byte{}, ErrContentNotFound
}

type pngDigestWriter struct {
	http.ResponseWriter
	hash hash.Hash
}

func newPNGDigestWriter(writer http.ResponseWriter) *pngDigestWriter {
	return &pngDigestWriter{ResponseWriter: writer, hash: sha256.New()}
}

func (writer *pngDigestWriter) Unwrap() http.ResponseWriter { return writer.ResponseWriter }

func (writer *pngDigestWriter) Write(data []byte) (int, error) {
	n, err := writer.ResponseWriter.Write(data)
	_, _ = writer.hash.Write(data[:n])
	return n, err
}

func (writer *pngDigestWriter) digest() [32]byte {
	var result [32]byte
	copy(result[:], writer.hash.Sum(nil))
	return result
}

// readPNGSource hashes and captures the classification prefix from one bounded
// provider stream. ProviderBytes includes any close-time probe.
func (broker *Broker) readPNGSource(ctx context.Context, asset AuthorizedAsset) (digest [32]byte, prefix []byte, providerBytes int64, resultErr error) {
	config, err := broker.config(ctx)
	if err != nil || !validBrokerConfig(config) || asset.Size <= 0 || asset.Size > config.MaxBytesPerRequest {
		return digest, nil, 0, ErrContentSourceUnavailable
	}
	limit := min(asset.Size, max(config.Classification.ScanBytes+1, max(config.Renderer.TextBytes, max(config.Renderer.HexBytes, 512))))
	source, err := broker.source.OpenContentSource(ctx, SourceRequest{
		Ref: asset.Ref, CatalogGenerationID: asset.CatalogGenerationID,
		ExpectedSource: asset.SourceFingerprint, ExpectedEntry: asset.EntryFingerprint,
		Mode: SourceModeSequential, MaxBytes: asset.Size,
	})
	if err != nil {
		return digest, nil, -1, err
	}
	var reader SourceReader
	defer func() {
		closeErr := source.Close()
		if reader != nil {
			providerBytes = reader.ProviderBytes()
		}
		if closeErr != nil {
			providerBytes = -1
		}
		if closeErr != nil || providerBytes < 0 || ctx.Err() != nil {
			resultErr = errors.Join(resultErr, closeErr, ctx.Err(), ErrContentSourceUnavailable)
		}
	}()
	stat, capabilities := source.Stat(), source.Capabilities()
	if stat.Size != asset.Size || stat.SourceFingerprint != asset.SourceFingerprint || stat.EntryFingerprint != asset.EntryFingerprint ||
		capabilities.Provider != asset.Provider || !capabilities.Sequential || source.Revalidate(ctx) != nil {
		return digest, nil, 0, ErrContentSourceUnavailable
	}
	reader = source.Reader()
	if reader == nil {
		return digest, nil, 0, ErrContentSourceUnavailable
	}
	prefix = make([]byte, int(limit))
	hasher := sha256.New()
	if _, err := io.ReadFull(reader, prefix); err != nil {
		return digest, prefix, 0, err
	}
	_, _ = hasher.Write(prefix)
	if _, err := io.CopyN(hasher, reader, asset.Size-limit); err != nil {
		return digest, prefix, 0, err
	}
	copy(digest[:], hasher.Sum(nil))
	return digest, prefix, 0, nil
}

func (broker *Broker) pngClassificationMatches(ctx context.Context, asset AuthorizedAsset, grant model.BackupAssetDeliveryGrant, prefix []byte) bool {
	config, err := broker.config(ctx)
	if err != nil || !validBrokerConfig(config) {
		return false
	}
	classifier, renderer, err := newBrokerPolicies(config)
	if err != nil {
		return false
	}
	classification, err := classifier.Classify(ctx, ClassificationRequest{
		Path: asset.Path, Name: asset.Name, SourceSize: asset.Size, ProviderMediaType: asset.MediaType,
		CatalogGenerationID: asset.CatalogGenerationID, SourceFingerprint: asset.SourceFingerprint,
		Search: searchClassificationEvidence(asset),
	}, bytes.NewReader(prefix))
	if err != nil || string(classification.Classification) != grant.Classification ||
		classification.PolicyRevision != int64(grant.ClassificationRevision) || classification.SourceRevision != grant.ClassificationSourceRevision {
		return false
	}
	plan, err := renderer.Prepare(RenderRequest{
		Action: DeliveryPreview, Renderer: RendererSafeRaster, Profile: ProfileRasterV1, Range: RangeNone,
		SourceSize: asset.Size, Prefix: prefix, ProviderMediaType: asset.MediaType, Filename: asset.Name,
	})
	return err == nil && plan.MediaType == "image/png"
}
