import chinese from './messages/zh-CN.json' with { type: 'json' };
import english from './messages/en.json' with { type: 'json' };

export const localeLabels = { 'zh-CN': '简体中文', en: 'English' };
export const defaultLocale = 'zh-CN';
export const localePreferenceKey = 'astra-operator.locale';
export const operatorTimeZone = 'UTC';
const catalogs = { 'zh-CN': chinese, en: english };

export function isLocale(value) {
  return Object.hasOwn(localeLabels, value);
}

export function preferredLocale(saved, browserLanguages) {
  if (isLocale(saved)) return saved;
  for (const language of browserLanguages) {
    const primary = language.toLowerCase().split('-')[0];
    if (primary === 'zh') return 'zh-CN';
    if (primary === 'en') return 'en';
  }
  return defaultLocale;
}

export function translate(locale, key, values) {
  const message = catalogs[locale][key];
  if (!message) throw new Error('Unknown operator message: ' + key);
  return values ? message.replace(/\{(\w+)\}/g, (placeholder, name) => (
    Object.hasOwn(values, name) ? String(values[name]) : placeholder
  )) : message;
}

export function hasMessage(key) {
  return Object.hasOwn(catalogs[defaultLocale], key);
}

export function describeError(locale, error) {
  if (error.detail) return error.detail;
  const key = 'error.' + error.code;
  if (Object.hasOwn(catalogs[locale], key)) return translate(locale, key);
  if (error.status === undefined && error.message) return error.message;
  return translate(locale, 'error.unknown');
}

export function legacyErrorMessage(code, detail) {
  if (detail) return detail;
  const key = 'error.' + code;
  return translate(defaultLocale, Object.hasOwn(catalogs[defaultLocale], key) ? key : 'error.unknown');
}

export function formatMessage(t, message) {
  if (typeof message === 'string') return message;
  const { key, values } = message;
  return t(key, values && Object.fromEntries(Object.entries(values).map(([name, value]) => [
    name, value && typeof value === 'object' ? formatMessage(t, value) : value,
  ])));
}

export const operatorTimeInput = { type: 'datetime-local', min: '1000-01-01T00:00', max: '9999-12-31T23:59' };

export function utcInstant(value) {
  return value ? new Date(value + 'Z').toISOString() : '';
}
