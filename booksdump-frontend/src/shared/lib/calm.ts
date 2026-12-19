import { useSyncExternalStore } from 'react';

const CHOICE_KEY = 'calm';
const MODEL_KEY = 'calm-model';

const BOOX_MODEL = /^(?:BOOX(?:[ _-]|$)|ONYX[ _-]?BOOX)/i;
const ONYX_MODEL =
    /^(?:NoteAir(?:2P?|[34]C)|NovaAirC|Nova3Color|Poke(?:2Color|3)|TabUltraCPro|GoColor7|KON_TIKI[23]?|Lomonosov3?|LIVINGSTONE[23]|FAUST[56]|MC_FAUST[23]|DARWIN[9X]|MC_DARWIN[678]|MC_GAMA4|MC_Cristo4|MC_NovaPro|VOLTA[45]|GALILEO|KANT2)$/i;
const OTHER_E_INK_MODEL = /^(?:HiBreak(?:[ _]|$)|HLTE(?:202N|203T|556N)$|HNR320T$)/i;

export const isEInkModel = (model: unknown): boolean =>
    typeof model === 'string' &&
    (BOOX_MODEL.test(model.trim()) ||
        ONYX_MODEL.test(model.trim()) ||
        OTHER_E_INK_MODEL.test(model.trim()));

const readStorage = (key: string): string | null => {
    try {
        return window.localStorage.getItem(key);
    } catch {
        return null;
    }
};

const writeStorage = (key: string, value: string) => {
    try {
        window.localStorage.setItem(key, value);
    } catch {
        // A blocked store must not block the switch for this page.
    }
};

// The choice made while this page is open, here or in another tab. It stands
// until the next load whatever becomes of the stored one.
let pageChoice: boolean | null = null;

const readChoice = (): boolean | null => {
    if (pageChoice !== null) return pageChoice;
    const choice = readStorage(CHOICE_KEY);
    return choice === 'on' ? true : choice === 'off' ? false : null;
};

const snapshot = () => document.documentElement.hasAttribute('data-calm');
const listeners = new Set<() => void>();
const subscribe = (listener: () => void) => {
    listeners.add(listener);
    return () => listeners.delete(listener);
};

const apply = (calm: boolean) => {
    document.documentElement.toggleAttribute('data-calm', calm);
    listeners.forEach((listener) => listener());
};

if (typeof window !== 'undefined') {
    window.addEventListener('storage', (event) => {
        if (event.key !== CHOICE_KEY) return;
        if (event.newValue !== 'on' && event.newValue !== 'off') return;
        pageChoice = event.newValue === 'on';
        apply(pageChoice);
    });
}

export const useCalm = (): boolean => useSyncExternalStore(subscribe, snapshot, () => false);

export const setCalm = (calm: boolean) => {
    pageChoice = calm;
    writeStorage(CHOICE_KEY, calm ? 'on' : 'off');
    apply(calm);
};

type HighEntropyNavigator = Navigator & {
    userAgentData?: {
        getHighEntropyValues?: (hints: string[]) => Promise<{ model?: string }>;
    };
};

/** The blocking startup script has already made the synchronous decision. */
export const initialiseCalm = () => {
    if (readChoice() !== null || snapshot()) return;
    const hints = (navigator as HighEntropyNavigator).userAgentData;
    if (!hints?.getHighEntropyValues) return;

    void hints
        .getHighEntropyValues(['model'])
        .then(({ model }) => {
            if (!isEInkModel(model)) return;
            writeStorage(MODEL_KEY, 'on');
            if (readChoice() === null) apply(true);
        })
        .catch(() => {
            // An unavailable hint is an ordinary screen until the reader says otherwise.
        });
};
