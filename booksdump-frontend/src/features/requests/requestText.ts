import type { TFunction } from 'i18next';

import type { PublicRequest, RequestStatus } from '@/api/requests';

/**
 * The words the request screens share: how many wait, where an appeared
 * book came from, and what a status is called to the reader.
 */

/** day writes a date as the mockups do: «03.12» this year, «03.12.2025» before. */
export function day(iso: string | undefined, withYear = false): string {
    if (!iso) return '';
    const when = new Date(iso);
    if (Number.isNaN(when.getTime())) return '';
    const dd = String(when.getDate()).padStart(2, '0');
    const mm = String(when.getMonth() + 1).padStart(2, '0');
    const year = when.getFullYear();
    return withYear || year !== new Date().getFullYear() ? `${dd}.${mm}.${year}` : `${dd}.${mm}`;
}

/** waitLine is «ждут 5», «ждут 5, вы среди них» or «ждёте только вы». */
export function waitLine(
    t: TFunction,
    request: Pick<PublicRequest, 'voters' | 'you_wait'>,
): string {
    if (request.you_wait) {
        return request.voters <= 1
            ? t('requests.waitOnlyYou')
            : t('requests.waitWithYou', { count: request.voters });
    }
    return t('requests.wait', { count: request.voters });
}

/** sourceLine is the «Появились» tab's line for how the book came. */
export function sourceLine(t: TFunction, request: PublicRequest): string {
    const source = request.source ?? 'catalog';
    return t(`requests.source.${source}`, { date: day(request.closed_at) });
}

/** The label of a status in the reader's own list. */
export function statusLabel(t: TFunction, status: RequestStatus): string {
    return t(`requests.status.${status}`);
}

/** authorOrNone is the author, or the words for a request without one. */
export function authorOrNone(t: TFunction, author: string): string {
    return author.trim() || t('requests.noAuthor');
}
