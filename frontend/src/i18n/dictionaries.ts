import { zh, type I18nKey } from './zh.ts';
import { zhTW } from './zhTW.ts';
import { en } from './en.ts';
import { ja } from './ja.ts';
import { fr } from './fr.ts';
import { es } from './es.ts';

export type { I18nKey };
export type Locale = 'zh' | 'zh-TW' | 'en' | 'ja' | 'fr' | 'es';

export const LOCALE_OPTIONS: ReadonlyArray<{ code: Locale; label: string; htmlLang: string }> = [
  { code: 'zh', label: '简体中文', htmlLang: 'zh-CN' },
  { code: 'zh-TW', label: '繁體中文', htmlLang: 'zh-TW' },
  { code: 'en', label: 'English', htmlLang: 'en' },
  { code: 'ja', label: '日本語', htmlLang: 'ja' },
  { code: 'fr', label: 'Français', htmlLang: 'fr' },
  { code: 'es', label: 'Español', htmlLang: 'es' },
];

export const dictionaries: Record<Locale, Record<I18nKey, string>> = {
  zh,
  'zh-TW': zhTW,
  en,
  ja,
  fr,
  es,
};

export function isLocale(value: string | null | undefined): value is Locale {
  return value === 'zh' || value === 'zh-TW' || value === 'en' || value === 'ja' || value === 'fr' || value === 'es';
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
  if (normalized.startsWith('fr')) return 'fr';
  if (normalized.startsWith('es')) return 'es';
  return 'en';
}

export function localeToHtmlLang(locale: Locale): string {
  return LOCALE_OPTIONS.find((opt) => opt.code === locale)?.htmlLang ?? 'en';
}
