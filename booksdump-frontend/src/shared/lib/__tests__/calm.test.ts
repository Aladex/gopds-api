import { isEInkModel } from '@/shared/lib/calm';

// The choice made on a page lives as long as the page: each test is a new one.
let initialiseCalm: typeof import('@/shared/lib/calm').initialiseCalm;
let setCalm: typeof import('@/shared/lib/calm').setCalm;

beforeEach(async () => {
    vi.resetModules();
    ({ initialiseCalm, setCalm } = await import('@/shared/lib/calm'));
    window.localStorage.clear();
    document.documentElement.removeAttribute('data-calm');
});

afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    document.documentElement.removeAttribute('data-calm');
});

describe('e-ink client-hint models', () => {
    it.each([
        'BOOX',
        'BOOX Note Air',
        'BOOX Leaf2',
        'BOOX NoteAir4C',
        'BOOX Go 6',
        'BOOX_Leaf2',
        'BOOX-Leaf2',
        'ONYX BOOX Note Air',
        'OnyxBooxII',
        'Onyx_Boox Leaf',
        'ONYX-BOOX Go 6',
        'NoteAir3C',
        'NoteAir2P',
        'NovaAirC',
        'Nova3Color',
        'Poke2Color',
        'Poke3',
        'TabUltraCPro',
        'GoColor7',
        'KON_TIKI',
        'KON_TIKI2',
        'Kon_Tiki3',
        'Lomonosov',
        'Lomonosov3',
        'LIVINGSTONE2',
        'LIVINGSTONE3',
        'FAUST5',
        'FAUST6',
        'MC_FAUST2',
        'MC_FAUST3',
        'DARWIN9',
        'DARWINX',
        'MC_DARWIN6',
        'MC_DARWIN7',
        'MC_DARWIN8',
        'MC_GAMA4',
        'MC_Cristo4',
        'MC_NovaPro',
        'VOLTA4',
        'VOLTA5',
        'GALILEO',
        'KANT2',
        'HiBreak',
        'HiBreak_RU',
        'HLTE202N',
        'HLTE203T',
        'HNR320T',
        'HLTE556N',
    ])('recognises %s', (model) => {
        expect(isEInkModel(model)).toBe(true);
    });

    it.each(['Redmi Note 12', 'Lenovo Tab M10', 'SM-N986B', 'Pixel 9', 'Infinix NOTE'])(
        'does not recognise the ordinary device %s',
        (model) => {
            expect(isEInkModel(model)).toBe(false);
        },
    );

    it.each(['kon_tiki3', 'livingstone3', 'mc_faust2', 'galileo'])(
        'matches the family case-insensitively: %s',
        (model) => {
            expect(isEInkModel(model)).toBe(true);
        },
    );

    it.each([
        'Pixel BOOX',
        'Samsung HLTE202N',
        'KANT2 Pro',
        'XKANT2',
        'MC_FAUST2 RU',
        'Onyx 2',
        'ONYX',
        'Onyx Note',
        'BOOXNote',
        'Samsung ONYX BOOX',
    ])('requires the whole model to match: %s', (model) => {
        expect(isEInkModel(model)).toBe(false);
    });
});

describe('asynchronous model detection', () => {
    const removed = (key: string | null, remove: () => void) => {
        remove();
        window.dispatchEvent(new StorageEvent('storage', { key, newValue: null }));
    };

    function modelAnswer(model: string) {
        const getHighEntropyValues = vi.fn().mockResolvedValue({ model });
        Object.defineProperty(navigator, 'userAgentData', {
            configurable: true,
            value: { getHighEntropyValues },
        });
        return getHighEntropyValues;
    }

    it('applies and remembers a known model', async () => {
        const getHighEntropyValues = modelAnswer('NoteAir3C');
        initialiseCalm();

        await vi.waitFor(() => expect(document.documentElement).toHaveAttribute('data-calm'));
        expect(getHighEntropyValues).toHaveBeenCalledWith(['model']);
        expect(window.localStorage.getItem('calm-model')).toBe('on');
    });

    it('does nothing for an unknown model', async () => {
        modelAnswer('Pixel 9');
        initialiseCalm();
        await Promise.resolve();
        await Promise.resolve();

        expect(document.documentElement).not.toHaveAttribute('data-calm');
        expect(window.localStorage.getItem('calm-model')).toBeNull();
    });

    it('does not ask for hints when the reader already made a choice', () => {
        const getHighEntropyValues = modelAnswer('NoteAir3C');
        window.localStorage.setItem('calm', 'off');
        initialiseCalm();
        expect(getHighEntropyValues).not.toHaveBeenCalled();
    });

    it.each([
        ['the store stays', () => {}],
        ['another tab clears the store', () => removed(null, () => window.localStorage.clear())],
        [
            'another tab removes it',
            () => removed('calm', () => window.localStorage.removeItem('calm')),
        ],
    ])('lets an off choice made while the answer is pending win: %s', async (_case, meanwhile) => {
        let answer!: (value: { model: string }) => void;
        Object.defineProperty(navigator, 'userAgentData', {
            configurable: true,
            value: {
                getHighEntropyValues: vi.fn(
                    () =>
                        new Promise<{ model: string }>((resolve) => {
                            answer = resolve;
                        }),
                ),
            },
        });
        initialiseCalm();
        setCalm(false);
        expect(window.localStorage.getItem('calm')).toBe('off');
        meanwhile();
        answer({ model: 'NoteAir3C' });
        await Promise.resolve();
        await Promise.resolve();

        expect(document.documentElement).not.toHaveAttribute('data-calm');
    });

    it('keeps the page choice when storage refuses the write and a model answer arrives later', async () => {
        let answer!: (value: { model: string }) => void;
        Object.defineProperty(navigator, 'userAgentData', {
            configurable: true,
            value: {
                getHighEntropyValues: vi.fn(
                    () =>
                        new Promise<{ model: string }>((resolve) => {
                            answer = resolve;
                        }),
                ),
            },
        });
        // A store of our own: whether the environment's setItem can be spied on
        // depends on the Node version.
        const refusedWrite = vi.fn(() => {
            throw new DOMException('denied', 'SecurityError');
        });
        vi.stubGlobal('localStorage', { getItem: () => null, setItem: refusedWrite });
        initialiseCalm();
        setCalm(false);
        expect(refusedWrite).toHaveBeenCalledWith('calm', 'off');
        expect(document.documentElement).not.toHaveAttribute('data-calm');

        answer({ model: 'NoteAir3C' });
        await Promise.resolve();
        await Promise.resolve();

        expect(document.documentElement).not.toHaveAttribute('data-calm');
    });
});
