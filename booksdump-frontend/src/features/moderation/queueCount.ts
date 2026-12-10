/**
 * queueCount is the moderators' badge: what waits in uploads ("20+" past
 * one page) plus what waits in requests, or nothing when nothing waits.
 */
export function queueCount(uploads?: string, requests?: number): string | undefined {
    const more = uploads?.endsWith('+') ?? false;
    const total = (uploads ? Number.parseInt(uploads, 10) || 0 : 0) + (requests ?? 0);
    if (total === 0) return undefined;
    return more ? `${total}+` : String(total);
}
