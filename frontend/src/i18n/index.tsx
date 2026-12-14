import React, { createContext, useCallback, useContext, useEffect, useMemo, useState } from 'react';
import {
  LOCALE_OPTIONS,
  detectLocale,
  dictionaries,
  isLocale,
  localeToHtmlLang,
  type I18nKey,
  type Locale,
} from './dictionaries.ts';
import { getStoredPref, setStoredPref } from '../utils/storage.ts';

export { LOCALE_OPTIONS, detectLocale, isLocale, localeToHtmlLang };
export type { I18nKey, Locale };

interface I18nContextValue {
  locale: Locale;
  setLocale: (loc: Locale) => void;
  toggleLocale: () => void;
  t: (key: I18nKey, vars?: Record<string, string | number>) => string;
}

const I18nContext = createContext<I18nContextValue>({
  locale: 'zh',
  setLocale: () => {},
  toggleLocale: () => {},
  t: (key) => dictionaries.zh[key],
});

export const I18nProvider: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const [locale, setLocaleState] = useState<Locale>(() => {
    const saved = getStoredPref('locale');
    if (isLocale(saved)) return saved;
    return detectLocale(navigator.language);
  });

  useEffect(() => {
    setStoredPref('locale', locale);
    document.documentElement.lang = localeToHtmlLang(locale);
  }, [locale]);

  const setLocale = useCallback((loc: Locale) => setLocaleState(loc), []);
  const toggleLocale = useCallback(
    () =>
      setLocaleState((cur) => {
        const idx = LOCALE_OPTIONS.findIndex((opt) => opt.code === cur);
        return LOCALE_OPTIONS[(idx + 1) % LOCALE_OPTIONS.length].code;
      }),
    [],
  );

  const t = useCallback(
    (key: I18nKey, vars?: Record<string, string | number>): string => {
      let text = dictionaries[locale][key] ?? dictionaries.en[key] ?? key;
      if (vars) {
        for (const [k, v] of Object.entries(vars)) {
          text = text.replaceAll(`{${k}}`, String(v));
        }
      }
      return text;
    },
    [locale],
  );

  const value = useMemo(() => ({ locale, setLocale, toggleLocale, t }), [locale, setLocale, toggleLocale, t]);

  return <I18nContext.Provider value={value}>{children}</I18nContext.Provider>;
};

export function useI18n(): I18nContextValue {
  return useContext(I18nContext);
}
