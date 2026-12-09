import { zh, type I18nKey } from './zh.ts';
import { zhTW } from './zhTW.ts';
import { en } from './en.ts';
import { ja } from './ja.ts';
import { ko } from './ko.ts';
import { fr } from './fr.ts';
import { de } from './de.ts';
import { es } from './es.ts';
import { pt } from './pt.ts';
import { ru } from './ru.ts';
import { it } from './it.ts';
import { vi } from './vi.ts';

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

export const dictionaries: Record<Locale, Record<I18nKey, string>> = {
  zh,
  'zh-TW': zhTW,
  en,
  ja,
  ko,
  fr,
  de,
  es,
  pt,
  ru,
  it,
  vi,
};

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
