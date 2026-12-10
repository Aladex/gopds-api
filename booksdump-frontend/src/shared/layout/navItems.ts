import { useTranslation } from 'react-i18next';

/**
 * The application's top-level sections, in the order they are shown.
 *
 * Favourites counts as one for the row, though its route carries a reader's own
 * list: it is where a reader goes, and the row says so.
 */

export interface NavItem {
    /** Stable key, independent of the translated label. */
    id: 'books' | 'favourites' | 'collections' | 'requests' | 'moderation' | 'admin';
    label: string;
    /** A count beside the label: the moderation queue's length. */
    count?: string;
    path: string;
    /** Matches every route belonging to the section, not just its landing page. */
    regex: RegExp;
}

/**
 * Moderation comes before the admin panel and, like it, is a workspace a
 * phone reaches through the profile.
 *
 * Built afresh on every render rather than memoised. It is a handful of small objects,
 * nobody puts the array in a dependency list, and a memo would have needed
 * i18n.language named by hand so the labels followed a language change —
 * a dependency the linter could not see and had to be told to ignore.
 */
export function useNavItems(
    isSuperuser: boolean,
    /** Given to a moderator once uploads or requests are open to them: the queue and its length. */
    moderation?: { count?: string; path?: string } | null,
    /** «Мам, купи», once the server has said requests are open to this reader. */
    requests = false,
): NavItem[] {
    const { t } = useTranslation();

    const items: NavItem[] = [
        { id: 'books', label: t('booksTab'), path: '/books/page/1', regex: /^\/books\/page\/\d+/ },
        {
            id: 'favourites',
            label: t('favouritesTab'),
            path: '/books/favorite/1',
            regex: /^\/books\/favorite(?:\/|$)/,
        },
        {
            id: 'collections',
            label: t('collectionsTab', 'Подборки'),
            path: '/collections',
            regex: /^\/collections/,
        },
    ];
    if (requests) {
        // The reader's own requests live on «Заявки и загрузки», a page of no
        // section, so the section does not claim /requests/mine.
        items.push({
            id: 'requests',
            label: t('requests.section'),
            path: '/requests',
            regex: /^\/requests(?!\/mine)(?:\/|$|\?)/,
        });
    }
    if (moderation) {
        items.push({
            id: 'moderation',
            label: t('moderation.link'),
            path: moderation.path ?? '/moderation/uploads',
            regex: /^\/moderation(?:\/|$)/,
            count: moderation.count,
        });
    }
    if (isSuperuser) {
        items.push({ id: 'admin', label: t('adminTab'), path: '/admin', regex: /^\/admin/ });
    }
    return items;
}

/** activeNavItem finds the section a path belongs to, or null outside them all. */
export function activeNavItem(items: NavItem[], pathname: string): NavItem | null {
    return items.find((item) => item.regex.test(pathname)) ?? null;
}
