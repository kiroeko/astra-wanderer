import { utcInstant } from './i18n/catalog.js';

export function economicInterval(fields) {
  let from, until;
  try {
    from = utcInstant(fields.get('from'));
    until = utcInstant(fields.get('until'));
  } catch {
    throw new Error('audit.invalidDate');
  }
  if (from && until && from >= until) throw new Error('audit.dateOrder');
  return { from, until };
}

export function exactAmount(value) {
  return typeof value === 'string' && /^-?\d+$/.test(value) ? BigInt(value) : value;
}
