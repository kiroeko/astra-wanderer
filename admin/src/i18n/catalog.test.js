import assert from 'node:assert/strict';
import { test } from 'vitest';
import chinese from './messages/zh-CN.json' with { type: 'json' };
import english from './messages/en.json' with { type: 'json' };
import { describeError, formatMessage, preferredLocale, translate, utcInstant } from './catalog.js';

test('operator locales share every message key and interpolation parameter', () => {
  const keys = Object.keys(chinese).sort();
  assert.deepEqual(Object.keys(english).sort(), keys);
  const parameters = (message) => [...message.matchAll(/\{(\w+)\}/g)].map((match) => match[1]).sort();
  for (const key of keys) {
    assert.ok(chinese[key].trim());
    assert.ok(english[key].trim());
    assert.deepEqual(parameters(chinese[key]), parameters(english[key]), key);
  }
});

test('explicit preference wins, with browser language and Chinese defaults', () => {
  assert.equal(preferredLocale('en', ['zh-CN']), 'en');
  assert.equal(preferredLocale(null, ['de-DE', 'en-US', 'zh-CN']), 'en');
  assert.equal(preferredLocale(null, ['zh-Hans-CN']), 'zh-CN');
  assert.equal(preferredLocale('de', []), 'zh-CN');
});

test('confirmation text and API failures can be relocalized after they are stored', () => {
  const operation = { key: 'app.operationDone', values: { operation: { key: 'app.drain' } } };
  for (const locale of ['en', 'zh-CN']) {
    const t = (key, fields) => translate(locale, key, fields);
    assert.equal(formatMessage(t, operation), t('app.operationDone', { operation: t('app.drain') }));
    assert.equal(describeError(locale, { code: 'forbidden' }), t('error.forbidden'));
    assert.equal(describeError(locale, { code: 'invalid', detail: 'English server diagnostic' }), t('error.invalid'));
    assert.equal(describeError(locale, { code: 'extension_validation', detail: 'specific detail' }), 'specific detail');
    assert.equal(describeError(locale, new Error('Unexpected client error')), t('error.unknown'));
  }
});


test('an operator schedule input always denotes the labeled UTC time', () => {
  assert.equal(utcInstant('2026-01-03T05:30'), '2026-01-03T05:30:00.000Z');
  assert.equal(utcInstant('2028-02-29 05:30:47.12'), '2028-02-29T05:30:47.120Z');
  assert.equal(utcInstant(''), '');
});

test('UTC schedule input rejects invalid dates and ambiguous formats', () => {
  for (const value of ['2027-02-29 12:00', '2026-05-21 24:00', '05/21/2026 12:00', '2026-05-21T12:00Z']) {
    assert.throws(() => utcInstant(value), RangeError);
  }
});
