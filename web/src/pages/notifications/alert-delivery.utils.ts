import type { AlertDeliveryRecord } from "@/types/domain";

/** Rows written before decisions were recorded have none and count as "deliver", as on the server. */
export function isPolicyBlocked(delivery: AlertDeliveryRecord): boolean {
  return Boolean(delivery.decision) && delivery.decision !== "deliver";
}

/** A manual resend needs a final failure: no automatic retry scheduled, no
 * policy decision against sending, and no earlier resend still unaccounted for. */
export function canResendDelivery(delivery: AlertDeliveryRecord, unknownIds?: ReadonlySet<string>): boolean {
  return delivery.status === "failed" && !delivery.nextRetryAt && !isPolicyBlocked(delivery) && !unknownIds?.has(delivery.id);
}
