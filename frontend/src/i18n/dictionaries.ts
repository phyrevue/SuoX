import type { I18nKey } from './zh.ts';
import { en } from './en.ts';

export type { I18nKey };
export type Locale =
  | 'zh'
  | 'zh-TW'
  | 'en'
  | 'ja'
  | 'ko'
  | 'fr'
  | 'de'
  | 'es'
  | 'pt'
  | 'ru'
  | 'it'
  | 'vi';

export const LOCALE_OPTIONS: ReadonlyArray<{ code: Locale; label: string; htmlLang: string }> = [
  { code: 'zh', label: '简体中文', htmlLang: 'zh-CN' },
  { code: 'zh-TW', label: '繁體中文', htmlLang: 'zh-TW' },
  { code: 'en', label: 'English', htmlLang: 'en' },
  { code: 'ja', label: '日本語', htmlLang: 'ja' },
  { code: 'ko', label: '한국어', htmlLang: 'ko' },
  { code: 'fr', label: 'Français', htmlLang: 'fr' },
  { code: 'de', label: 'Deutsch', htmlLang: 'de' },
  { code: 'es', label: 'Español', htmlLang: 'es' },
  { code: 'pt', label: 'Português', htmlLang: 'pt' },
  { code: 'ru', label: 'Русский', htmlLang: 'ru' },
  { code: 'it', label: 'Italiano', htmlLang: 'it' },
  { code: 'vi', label: 'Tiếng Việt', htmlLang: 'vi' },
];

export type Dictionary = Record<I18nKey, string>;

/** English ships in the main bundle: it is the fallback for missing keys and the pre-load default. */
export const fallbackDictionary: Dictionary = en;

// Every other locale is a separate chunk, loaded on first use (about 20 KB of
// source each), so the main bundle carries one language instead of twelve.
const loaders: Record<Locale, () => Promise<Dictionary>> = {
  zh: () => import('./zh.ts').then((m) => m.zh),
  'zh-TW': () => import('./zhTW.ts').then((m) => m.zhTW),
  en: () => Promise.resolve(en),
  ja: () => import('./ja.ts').then((m) => m.ja),
  ko: () => import('./ko.ts').then((m) => m.ko),
  fr: () => import('./fr.ts').then((m) => m.fr),
  de: () => import('./de.ts').then((m) => m.de),
  es: () => import('./es.ts').then((m) => m.es),
  pt: () => import('./pt.ts').then((m) => m.pt),
  ru: () => import('./ru.ts').then((m) => m.ru),
  it: () => import('./it.ts').then((m) => m.it),
  vi: () => import('./vi.ts').then((m) => m.vi),
};

const loaded = new Map<Locale, Dictionary>([['en', en]]);
const inflight = new Map<Locale, Promise<Dictionary>>();

/** The dictionary for `locale` if it has finished loading. */
export function getLoadedDictionary(locale: Locale): Dictionary | undefined {
  return loaded.get(locale);
}

/** Loads (once) and caches the dictionary for `locale`. */
export function loadDictionary(locale: Locale): Promise<Dictionary> {
  const ready = loaded.get(locale);
  if (ready) return Promise.resolve(ready);
  let pending = inflight.get(locale);
  if (!pending) {
    pending = loaders[locale]()
      .then((dict) => {
        loaded.set(locale, dict);
        return dict;
      })
      .finally(() => inflight.delete(locale));
    inflight.set(locale, pending);
  }
  return pending;
}

/** Loads every locale; used by tests that compare dictionaries. */
export async function loadAllDictionaries(): Promise<Record<Locale, Dictionary>> {
  const entries = await Promise.all(
    LOCALE_OPTIONS.map(async ({ code }) => [code, await loadDictionary(code)] as const),
  );
  return Object.fromEntries(entries) as Record<Locale, Dictionary>;
}

const LOCALE_SET = new Set<string>(LOCALE_OPTIONS.map((opt) => opt.code));

export function isLocale(value: string | null | undefined): value is Locale {
  return typeof value === 'string' && LOCALE_SET.has(value);
}

export function detectLocale(language: string | null | undefined): Locale {
  const normalized = (language ?? '').trim().toLowerCase().replaceAll('_', '-');
  if (normalized.startsWith('zh')) {
    if (
      normalized.includes('hant') ||
      normalized.startsWith('zh-tw') ||
      normalized.startsWith('zh-hk') ||
      normalized.startsWith('zh-mo')
    ) {
      return 'zh-TW';
    }
    return 'zh';
  }
  if (normalized.startsWith('ja')) return 'ja';
  if (normalized.startsWith('ko')) return 'ko';
  if (normalized.startsWith('fr')) return 'fr';
  if (normalized.startsWith('de')) return 'de';
  if (normalized.startsWith('es')) return 'es';
  if (normalized.startsWith('pt')) return 'pt';
  if (normalized.startsWith('ru')) return 'ru';
  if (normalized.startsWith('it')) return 'it';
  if (normalized.startsWith('vi')) return 'vi';
  return 'en';
}

export function localeToHtmlLang(locale: Locale): string {
  return LOCALE_OPTIONS.find((opt) => opt.code === locale)?.htmlLang ?? 'en';
}
