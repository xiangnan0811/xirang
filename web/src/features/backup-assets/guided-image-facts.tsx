import { useTranslation } from "react-i18next";

import type { GuidedLaunchPreview } from "@/lib/api/guided-launch-preview-api";

const P = "guidedPreflight.preview";

/**
 * Reusable image cache/bundle and architecture compatibility rows for single and batch restore previews.
 * Absent optional fields stay unknown instead of assuming downloads or compatibility.
 */
export function GuidedImageFacts({ preview }: { preview: GuidedLaunchPreview }) {
  const { t } = useTranslation();
  const unknown = <span className="text-muted-foreground">{t("guidedPreflight.review.unknown")}</span>;

  let imagesText: string | null;
  if (preview.imagesCached === true) {
    imagesText = t(`${P}.imagesCached`);
  } else if (preview.imagesCached === false) {
    imagesText = preview.imagesBundled === true
      ? t(`${P}.imagesFromBundle`)
      : preview.imagesBundled === false
        ? t(`${P}.imagesPartialOrMissing`)
        : t(`${P}.imagesNotCachedUnknownBundle`);
  } else if (preview.imagesBundled === true) {
    imagesText = t(`${P}.imagesUnknownWithBundle`);
  } else if (preview.imagesBundled === false) {
    imagesText = t(`${P}.imagesUnknownWithoutFullBundle`);
  } else {
    imagesText = null;
  }

  return (
    <dl className="grid min-w-0 gap-2">
      <div className="grid min-w-0 gap-0.5 sm:grid-cols-[8rem_minmax(0,1fr)] sm:gap-3">
        <dt className="text-xs text-muted-foreground">{t(`${P}.images`)}</dt>
        <dd className="min-w-0 break-words text-sm">{imagesText ?? unknown}</dd>
      </div>
      <div className="grid min-w-0 gap-0.5 sm:grid-cols-[8rem_minmax(0,1fr)] sm:gap-3">
        <dt className="text-xs text-muted-foreground">{t(`${P}.platform`)}</dt>
        <dd className="min-w-0 break-words text-sm">
          {preview.platformCompatible === true
            ? t(`${P}.platformCompatible`)
            : preview.platformCompatible === false
              ? <span className="text-[hsl(var(--warning-text))]">{t(`${P}.platformIncompatible`)}</span>
              : unknown}
        </dd>
      </div>
    </dl>
  );
}
