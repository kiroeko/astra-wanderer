import React, { useCallback, useEffect, useId, useRef } from 'react';
import { CalendarDays } from 'lucide-react';
import { utcInstant } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

export function UtcDateTimeInput({ label, name, seconds = false, minYear = 1000, value, onValueChange, required, autoFocus }) {
  const { t } = useLocale();
  const id = useId();
  const field = useRef(null);
  const picker = useRef(null);
  const format = seconds ? 'YYYY-MM-DD HH:mm:ss' : 'YYYY-MM-DD HH:mm';
  const minimum = String(minYear).padStart(4, '0');
  const instruction = t('common.utcFormat', { format });
  const canPick = typeof HTMLInputElement.prototype.showPicker === 'function';
  const validate = useCallback((input) => {
    let error = '';
    try {
      const instant = utcInstant(input.value);
      if ((instant && instant.slice(0, 4) < minimum) || (input.value && !instant)) error = instruction;
    } catch { error = instruction; }
    input.setCustomValidity(error);
  }, [instruction, minimum]);

  useEffect(() => { validate(field.current); }, [value, validate]);
  useEffect(() => {
    const input = field.current;
    const form = input.form;
    const reset = () => input.setCustomValidity('');
    form?.addEventListener('reset', reset);
    return () => form?.removeEventListener('reset', reset);
  }, []);

  function showPicker() {
    picker.current.value = field.current.value.trim().replace(' ', 'T');
    try { picker.current.showPicker(); }
    catch { field.current.focus(); }
  }

  function choose(event) {
    const next = event.target.value.replace('T', ' ');
    field.current.value = next;
    validate(field.current);
    onValueChange?.(next);
  }

  return <div className="utc-date-field">
    <label htmlFor={id}>{label}</label>
    <div className="utc-date-control">
      <input id={id} ref={field} name={name} value={value} required={required} autoFocus={autoFocus} type="text"
        placeholder={format} title={instruction} autoComplete="off" spellCheck={false} maxLength={23}
        onChange={(event) => { validate(event.currentTarget); onValueChange?.(event.currentTarget.value); }} />
      {canPick && <>
        <button type="button" className="secondary utc-calendar" onClick={showPicker}
          aria-label={t('common.chooseDateTime', { field: label })}><CalendarDays size={17} /></button>
        <input className="utc-native-picker" type="datetime-local" form="" tabIndex={-1} aria-hidden="true" ref={picker}
          min={minimum + '-01-01T00:00'} max="9999-12-31T23:59:59" step={seconds ? 1 : 60} onChange={choose} />
      </>}
    </div>
  </div>;
}
