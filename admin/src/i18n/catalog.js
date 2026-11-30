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

export function modeLabel(t, key, name) {
  const label = 'mode.' + key;
  return name || (hasMessage(label) ? t(label) : key);
}

export function describeError(locale, error) {
  const key = 'error.' + error.code;
  if (Object.hasOwn(catalogs[locale], key)) return translate(locale, key);
  return error.detail || translate(locale, 'error.unknown');
}

export function formatMessage(t, message) {
  if (typeof message === 'string') return message;
  const { key, values } = message;
  return t(key, values && Object.fromEntries(Object.entries(values).map(([name, value]) => [
    name, value && typeof value === 'object' ? formatMessage(t, value) : value,
  ])));
}

export function utcInstant(value) {
  const text = String(value ?? '').trim();
  if (!text) return '';
  const parts = /^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2})(?::(\d{2})(?:\.(\d{1,3}))?)?$/.exec(text);
  if (!parts) throw new RangeError('Invalid UTC date and time');
  const [, date, minutes, seconds = '00', fraction = ''] = parts;
  const iso = date + 'T' + minutes + ':' + seconds + '.' + fraction.padEnd(3, '0') + 'Z';
  if (new Date(iso).toISOString() !== iso) throw new RangeError('Invalid UTC date and time');
  return iso;
}
