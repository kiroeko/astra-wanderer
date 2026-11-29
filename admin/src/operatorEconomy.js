import { operatorTimeInput, utcInstant } from './i18n/catalog.js';

export const economicDateInput = { ...operatorTimeInput, min: '0001-01-01T00:00:00', max: '9999-12-31T23:59:59', step: '1' };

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
