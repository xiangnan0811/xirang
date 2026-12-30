import type {
  BackupAsset,
  BackupProcessingFallbackAction,
  BackupProcessingProduct,
  BackupProcessingRepresentation,
} from "@/types/domain";

/** "failed" keeps the accepted work cancelable; "unknown" means the server never said whether it accepted it. */
export type ProcessingCancelStatus = "idle" | "pending" | "failed" | "unknown";

export type BackupAssetsProcessingState = {
  revision: number;
  status: "idle" | "loading" | "ready" | "error";
  products: BackupProcessingProduct[];
  active: BackupProcessingProduct | null;
  error: Error | null;
  cancel: ProcessingCancelStatus;
  /** A clean scan has sent its one thumbnail request and has no reply yet. */
  continuing: boolean;
};

export type BackupAssetsProcessingAction =
  | { type: "reset"; revision: number }
  | { type: "loading"; revision: number; continuing?: true }
  | { type: "canceling"; revision: number }
  | {
      type: "resolved";
      revision: number;
      products: BackupProcessingProduct[];
      active?: BackupProcessingProduct | null;
      cancel?: "failed";
    }
  | { type: "failed"; revision: number; error: Error; cancel?: "unknown" };

export function createBackupAssetsProcessingState(revision = 0): BackupAssetsProcessingState {
  return { revision, status: "idle", products: [], active: null, error: null, cancel: "idle", continuing: false };
}

export function processingStateReducer(
  state: BackupAssetsProcessingState,
  action: BackupAssetsProcessingAction
): BackupAssetsProcessingState {
  if (action.type !== "reset" && action.revision !== state.revision) return state;
  switch (action.type) {
    case "reset":
      return createBackupAssetsProcessingState(action.revision);
    case "loading":
      return { ...state, status: "loading", error: null, cancel: "idle", continuing: action.continuing === true };
    case "canceling":
      return { ...state, cancel: "pending" };
    case "resolved":
      return {
        ...state,
        status: "ready",
        products: [...action.products],
        active: action.active === undefined ? state.active : action.active,
        error: null,
        cancel: action.cancel ?? "idle",
        continuing: false,
      };
    case "failed":
      return {
        ...state,
        status: "error",
        error: action.error,
        cancel: action.cancel ?? "idle",
        continuing: false,
      };
  }
}

/** The security scan the server runs before it can produce a thumbnail. */
export function isThumbnailScan(product: BackupProcessingProduct): boolean {
  return product.representation === "thumbnail" &&
    product.capability === "malware.scan" &&
    product.profile === "signature_scan_v1";
}

/** True once the server itself has recognized a file with no recorded type as a thumbnail source. */
export function isServerConfirmedRaster(asset: BackupAsset, products: readonly BackupProcessingProduct[]): boolean {
  return asset.mimeType === "" && products.some((product) =>
    isThumbnailScan(product) || (
      product.representation === "thumbnail" &&
      product.capability === "image.thumbnail" &&
      product.profile === "raster_thumbnail_v1"
    )
  );
}

export function selectProcessingRepresentation(asset: BackupAsset): BackupProcessingRepresentation {
  const mediaType = asset.mimeType.toLowerCase();
  if (mediaType.startsWith("image/")) return "thumbnail";
  if (mediaType.startsWith("audio/") || mediaType.startsWith("video/")) return "media_preview";
  if (mediaType === "application/pdf" || mediaType.includes("officedocument") || mediaType.includes("opendocument")) {
    return "document_pages";
  }
  if (mediaType === "application/zip" || mediaType.includes("tar") || mediaType.includes("gzip") || mediaType.includes("zstd")) {
    return "archive_index";
  }
  return "text";
}

export function selectProcessingFallback(product: BackupProcessingProduct): BackupProcessingFallbackAction | null {
  if (product.fallbackActions.includes("native_preview")) return "native_preview";
  if (product.fallbackActions.includes("download")) return "download";
  return null;
}
