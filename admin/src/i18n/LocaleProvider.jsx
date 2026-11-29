import React, { createContext, useContext, useEffect, useMemo, useState } from 'react';
import { describeError, isLocale, localeLabels, localePreferenceKey, operatorTimeZone, preferredLocale, translate } from './catalog.js';

const OperatorLocale = createContext(null);

function readLocale() {
  let saved;
  try { saved = localStorage.getItem(localePreferenceKey); } catch { /* Storage can be disabled by the browser. */ }
  return preferredLocale(saved, navigator.languages || [navigator.language]);
}

export function LocaleProvider({ children }) {
  const [locale, chooseLocale] = useState(readLocale);
  useEffect(() => {
    document.documentElement.lang = locale;
    document.title = translate(locale, 'app.title');
  }, [locale]);
  const language = useMemo(() => {
    const date = new Intl.DateTimeFormat(locale, { dateStyle: 'short', timeStyle: 'short', timeZone: operatorTimeZone });
    const preciseDate = new Intl.DateTimeFormat(locale, { dateStyle: 'short', timeStyle: 'medium', timeZone: operatorTimeZone });
    const formattedNumber = new Intl.NumberFormat(locale);
    const time = (value, seconds = false) => value ? (seconds ? preciseDate : date).format(new Date(value)) + ' ' + operatorTimeZone : '—';
    return {
      locale,
      t: (key, values) => translate(locale, key, values),
      errorText: (error) => describeError(locale, error),
      time,
      number: (value) => value == null ? '—' : formattedNumber.format(value),
      setLocale(next) {
        if (!isLocale(next)) return;
        chooseLocale(next);
        try { localStorage.setItem(localePreferenceKey, next); } catch { /* The current tab still switches. */ }
      },
    };
  }, [locale]);
  return <OperatorLocale.Provider value={language}>{children}</OperatorLocale.Provider>;
}

export function useLocale() {
  return useContext(OperatorLocale);
}

export function LanguageSelect() {
  const { locale, setLocale, t } = useLocale();
  return <select className="locale-select" aria-label={t('app.language')} value={locale}
    onChange={(event) => setLocale(event.target.value)}>
    {Object.entries(localeLabels).map(([value, label]) => <option key={value} value={value} lang={value}>{label}</option>)}
  </select>;
}
