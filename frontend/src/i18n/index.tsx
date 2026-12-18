import React, { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import {
  LOCALE_OPTIONS,
  detectLocale,
  fallbackDictionary,
  getLoadedDictionary,
  isLocale,
  loadDictionary,
  localeToHtmlLang,
  type Dictionary,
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

function format(dict: Dictionary, key: I18nKey, vars?: Record<string, string | number>): string {
  let text = dict[key] ?? fallbackDictionary[key] ?? key;
  if (vars) {
    for (const [k, v] of Object.entries(vars)) {
      text = text.replaceAll(`{${k}}`, String(v));
    }
  }
  return text;
}

const I18nContext = createContext<I18nContextValue>({
  locale: 'en',
  setLocale: () => {},
  toggleLocale: () => {},
  t: (key, vars) => format(fallbackDictionary, key, vars),
});

/** The saved locale, or the best match for the browser language. */
export function initialLocale(): Locale {
  const saved = getStoredPref('locale');
  if (isLocale(saved)) return saved;
  return detectLocale(navigator.language);
}

/**
 * Loads the initial locale's dictionary. Await it before the first render so
 * the UI never flashes the English fallback; failures fall back to English.
 */
export function preloadInitialLocale(): Promise<void> {
  return loadDictionary(initialLocale()).then(
    () => undefined,
    () => undefined,
  );
}

export const I18nProvider: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  // Locale and dictionary change together, only once the dictionary is loaded,
  // so a locale switch never renders the new language half-translated.
  const [state, setState] = useState<{ locale: Locale; dict: Dictionary }>(() => {
    const locale = initialLocale();
    return { locale, dict: getLoadedDictionary(locale) ?? fallbackDictionary };
  });
  const latestRequest = useRef(0);
  const localeRef = useRef(state.locale);
  localeRef.current = state.locale;

  const setLocale = useCallback((loc: Locale) => {
    const request = ++latestRequest.current;
    const ready = getLoadedDictionary(loc);
    if (ready) {
      setState({ locale: loc, dict: ready });
      return;
    }
    loadDictionary(loc).then(
      (dict) => {
        if (latestRequest.current === request) setState({ locale: loc, dict });
      },
      () => {
        // Keep the current language if a chunk fails to load.
      },
    );
  }, []);

  // If the initial dictionary was not preloaded, load it now.
  useEffect(() => {
    if (!getLoadedDictionary(state.locale)) setLocale(state.locale);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    setStoredPref('locale', state.locale);
    document.documentElement.lang = localeToHtmlLang(state.locale);
  }, [state.locale]);

  const toggleLocale = useCallback(() => {
    const idx = LOCALE_OPTIONS.findIndex((opt) => opt.code === localeRef.current);
    setLocale(LOCALE_OPTIONS[(idx + 1) % LOCALE_OPTIONS.length].code);
  }, [setLocale]);

  const t = useCallback(
    (key: I18nKey, vars?: Record<string, string | number>) => format(state.dict, key, vars),
    [state.dict],
  );

  const value = useMemo(
    () => ({ locale: state.locale, setLocale, toggleLocale, t }),
    [state.locale, setLocale, toggleLocale, t],
  );

  return <I18nContext.Provider value={value}>{children}</I18nContext.Provider>;
};

export function useI18n(): I18nContextValue {
  return useContext(I18nContext);
}
