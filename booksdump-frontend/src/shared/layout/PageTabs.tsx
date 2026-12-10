import React from 'react';
import { Link as RouterLink } from 'react-router';

import { cn } from '@/shared/lib/utils';
import { useTravellingUnderline } from '@/shared/hooks/useTravellingUnderline';
import NavUnderline from '@/shared/layout/NavUnderline';

export interface PageTab {
    /** The tab's address; the tab is current while the path starts with it. */
    path: string;
    label: React.ReactNode;
    /** A short count beside the label, such as a queue's length. */
    count?: React.ReactNode;
}

type PageTabsProps = {
    tabs: PageTab[];
    /** The current path; the longest tab path it starts with is current. */
    pathname: string;
    /** The row's accessible name. */
    label: string;
};

/**
 * PageTabs is a page's own row of sections under its heading: the admin
 * panel's row, shared, so the uploads page and the moderation page start
 * with it and a feature adds itself as one more tab.
 *
 * Tabs to look at and links to use: each section has a URL of its own and
 * the page below is rendered by the router, so these stay anchors (middle
 * click and open-in-new-tab keep working) and nothing claims to own a
 * tabpanel it does not. They wrap rather than scroll: a row that scrolls
 * hides half of them behind a gesture nobody makes.
 */
const PageTabs: React.FC<PageTabsProps> = ({ tabs, pathname, label }) => {
    const current = tabs
        .filter((tab) => pathname === tab.path || pathname.startsWith(`${tab.path}/`))
        .sort((a, b) => b.path.length - a.path.length)[0]?.path;

    // One bar that travels, as in the header. The row wraps onto a second
    // line, so the bar carries a vertical position too and follows the active
    // link down when the window narrows. The labels and counts are in the
    // shape: another language or a new count changes the widths it measured.
    const { containerRef, setItemRef, box, placed } = useTravellingUnderline<HTMLAnchorElement>(
        current,
        tabs.map((tab) => `${tab.path}:${String(tab.label)}:${String(tab.count ?? '')}`).join('|'),
    );

    return (
        <nav
            ref={containerRef}
            aria-label={label}
            className="relative flex flex-wrap items-center gap-x-1 gap-y-1"
        >
            {tabs.map((tab) => {
                const active = tab.path === current;
                return (
                    <RouterLink
                        key={tab.path}
                        to={tab.path}
                        ref={setItemRef(tab.path)}
                        aria-current={active ? 'page' : undefined}
                        className={cn(
                            // no-underline and an explicit colour because
                            // Tailwind runs without preflight, so a bare <a>
                            // would arrive browser-blue and underlined. The
                            // border stays transparent on every link so the
                            // row keeps its height; the bar below draws the mark.
                            'inline-flex h-9 items-center gap-1.5 border-b-2 border-transparent px-2 text-sm font-medium whitespace-nowrap no-underline sm:px-3 sm:text-[13px]',
                            'transition-colors motion-reduce:transition-none',
                            'outline-none focus-visible:ring-[3px] focus-visible:ring-focus',
                            active
                                ? 'text-foreground'
                                : 'text-muted-foreground hover:text-foreground',
                        )}
                    >
                        {tab.label}
                        {tab.count !== undefined && (
                            <span className="text-xs font-normal tabular-nums text-muted-foreground">
                                {tab.count}
                            </span>
                        )}
                    </RouterLink>
                );
            })}
            <NavUnderline box={box} placed={placed} className="bg-foreground" />
        </nav>
    );
};

export default PageTabs;
