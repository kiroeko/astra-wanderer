import React, { useCallback, useEffect, useState } from 'react';
import { Card, PageStatus, Table, usePage } from './OperatorUI.jsx';
import { operatorTimeInput, utcInstant } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { segmentDescription } from './segmentDescription.js';

const configPath = '/v1/admin/configs';
const definitionsPath = '/v1/admin/config-definitions';
const configKeyPattern = '[A-Za-z0-9_.\\u002d]{1,48}';

function definitionTitle(t, item) {
  return item.key === 'farm-harvest' ? t('config.farm.title') : item.schema.title;
}

const fieldTypes = ['string', 'integer', 'number', 'boolean'];
const rootKeywords = ['$schema', '$id', 'type', 'title', 'description', 'properties', 'required', 'additionalProperties', 'default'];
const fieldKeywords = ['type', 'title', 'description', 'default', 'minimum', 'maximum', 'minLength', 'maxLength'];
const isObject = (value) => value !== null && typeof value === 'object' && !Array.isArray(value);

function simpleFields(schema) {
  if (schema?.type !== 'object' || !isObject(schema.properties) ||
      isObject(schema.additionalProperties) || Object.keys(schema).some((key) => !rootKeywords.includes(key)) ||
      schema.required?.some((key) => !Object.hasOwn(schema.properties, key))) return null;
  const fields = Object.entries(schema.properties);
  if (!fields.length || fields.some(([, field]) => !fieldTypes.includes(field?.type) ||
      Object.keys(field).some((key) => !fieldKeywords.includes(key)) ||
      [field.minimum, field.maximum].some((bound) => bound != null && (!Number.isFinite(bound) ||
        Number.isInteger(bound) && !Number.isSafeInteger(bound))))) return null;
  return fields;
}

function readFields(text, fields) {
  if (!fields) return null;
  let value;
  try { value = JSON.parse(text); } catch { return null; }
  if (!isObject(value)) return null;
  // Require an exact round trip before mapping raw JSON into JavaScript controls.
  // This also catches duplicate keys and numbers outside JavaScript's precision.
  const compact = text.replace(/"(?:\\.|[^"\\])*"|\s+/g, (token) => token.startsWith('"') ? token : '');
  if (JSON.stringify(value) !== compact) return null;
  for (const [name, item] of Object.entries(value)) {
    const type = fields.find(([key]) => key === name)?.[1].type;
    if (type === 'integer' ? !Number.isSafeInteger(item) : typeof item !== type) return null;
  }
  return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, String(item)]));
}

function writeFields(values, fields) {
  const entries = [];
  for (const [key, field] of fields) {
    if (!Object.hasOwn(values, key)) continue;
    const value = values[key];
    if (value === '' && field.type !== 'string') continue;
    entries.push(`  ${JSON.stringify(key)}: ${field.type === 'string' ? JSON.stringify(value) : value}`);
  }
  return entries.length ? `{\n${entries.join(',\n')}\n}` : '{}';
}

function FieldInput({ configKey, name, field, required, values, update }) {
  const { t, number } = useLocale();
  const included = required || Object.hasOwn(values, name);
  const value = Object.hasOwn(values, name) ? values[name] : '';
  const farmTurnips = configKey === 'farm-harvest' && name === 'turnip_quantity';
  const title = farmTurnips ? t('config.farm.turnipTitle') : field.title || name;
  const description = farmTurnips ? t('config.farm.turnipDescription') : field.description;
  const limits = Object.entries(field)
    .filter(([key]) => ['minimum', 'maximum', 'minLength', 'maxLength'].includes(key))
    .map(([key, limit]) => t('config.field.' + key, { limit: number(limit) }));
  const hint = [description, ...limits].filter(Boolean).join(' · ');
  return <div className="config-field">
    {!required && <label className="config-include"><input type="checkbox" checked={included}
      onChange={(e) => update(name, e.target.checked ? (field.type === 'boolean' ? 'false' : '') : undefined)} />
      {t('config.field.include', { title })}</label>}
    <label>{required ? t('config.field.required', { title }) : title}
      {field.type === 'boolean' ? <select disabled={!included} value={value} required={included}
        onChange={(e) => update(name, e.target.value)}><option value="">{t('config.field.choose')}</option>
        <option value="true">{t('config.field.yes')}</option><option value="false">{t('config.field.no')}</option></select> :
        <input disabled={!included} type={field.type === 'string' ? 'text' : 'number'} value={value}
          min={field.minimum} max={field.maximum} step={field.type === 'integer' ? 1 : 'any'}
          required={included && (field.type !== 'string' || !Object.hasOwn(values, name) || field.minLength > 0)}
          onChange={(e) => update(name, e.target.value)} />}
    </label>{hint && <small>{hint}</small>}
  </div>;
}

function ConfigReleaseEditor({ definitions, definitionsLoaded, writable, action, api, refreshKey, changed }) {
  const { t, time, number, errorText } = useLocale();
  const [selected, select] = useState('');
  const [customKey, setCustomKey] = useState('');
  const [drafts, setDrafts] = useState(new Map());
  const [error, setError] = useState(null);
  const [segmentId, setSegmentId] = useState('');
  const segmentPage = usePage(api, writable ? '/v1/admin/config-segments' : null, refreshKey);
  const segments = segmentPage.data?.segments;
  const segment = segments?.find(({ id }) => id === segmentId);
  const canPublish = definitionsLoaded && (!segmentId || Boolean(segment));
  const key = selected || customKey.trim();
  const definition = definitions.find((item) => item.key === key);
  const fields = selected ? simpleFields(definition?.schema) : null;
  const seed = (selected && definition?.defaultJSON) || '{}';
  const draft = drafts.get(selected) ?? { raw: seed, fields: readFields(seed, fields) };
  const raw = draft.fields && fields ? writeFields(draft.fields, fields) : draft.raw;
  const editable = readFields(raw, fields);
  const required = definition?.schema?.required ?? [];
  const currentDescription = segment ? segmentDescription(t, segment) : '';
  function change(next) {
    setDrafts((previous) => new Map(previous).set(selected, next));
    setError(null);
  }
  function update(name, value) {
    const next = { ...draft.fields, [name]: value };
    if (value === undefined) delete next[name];
    change({ raw, fields: next });
  }
  function publish(event) {
    event.preventDefault();
    if (!canPublish) return;
    try {
      if (!isObject(JSON.parse(raw))) throw new Error();
    } catch {
      setError({ key: 'config.invalidJSON' });
      return;
    }
    const form = new FormData(event.currentTarget);
    const rollout = Number(form.get('rollout'));
    let effective;
    try { effective = utcInstant(form.get('effective')); }
    catch {
      setError({ key: 'config.invalidSchedule' });
      return;
    }
    const metadata = JSON.stringify({ key, effective_at: effective || null,
      rollout_percent: rollout, ...(segmentId ? { segment_id: segmentId } : {}) });
    // Embed the validated JSON text itself; parsing and re-stringifying would round large values.
    action({
      title: { key: 'config.publish' },
      target: { key: 'config.review', values: {
        key, scope: segmentId ? { key: 'config.segmentScope', values: { id: segmentId } } : { key: 'config.allPlayers' },
        percent: number(rollout), effective: effective ? time(effective, true) : { key: 'config.immediate' },
      } },
      path: configPath,
      method: 'POST',
      requestKey: crypto.randomUUID(),
      rawBody: metadata.slice(0, -1) + ',"value":' + raw + '}',
      refreshGlobal: false,
      onSuccess: () => {
        setError(null);
        changed();
        return { key: 'config.published' };
      },
      onError: (failure) => {
        if (failure.status !== 400 || !failure.detail) return false;
        setError({ key: 'config.invalidServer', diagnostic: failure.detail });
        return true;
      },
    });
  }

  function reset() {
    action({
      title: { key: 'config.resetTitle' },
      target: { key: 'config.resetEffect', values: { key } },
      path: configPath + '/' + encodeURIComponent(key),
      method: 'DELETE',
      requestKey: crypto.randomUUID(),
      destructive: true,
      refreshGlobal: false,
      onSuccess: () => {
        setError(null);
        changed();
        return { key: 'config.resetSaved' };
      },
    });
  }

  return <form className="season-form config-editor" onSubmit={publish}>
    <label>{t('config.key')}<select aria-label={t('config.key')} value={selected} onChange={(event) => { select(event.target.value); setError(null); }}>
      <option value="">{t(writable ? 'config.customOption' : 'config.registeredOption')}</option>
      {definitions.map((item) => {
        const title = definitionTitle(t, item);
        return <option key={item.key} value={item.key}>{title ? t('config.definition', { key: item.key, title }) : item.key}</option>;
      })}
    </select></label>
    {!selected && writable && <label>{t('config.customKey')}<input maxLength={48} pattern={configKeyPattern} required
      value={customKey} onChange={(event) => { setCustomKey(event.target.value); setError(null); }} /></label>}
    {definition && <section className="config-schema">{definition.schema.description && <p>{definition.schema.description}</p>}
      <details><summary>{t('config.viewSchema')}</summary><pre>{definition.schemaJSON ?? JSON.stringify(definition.schema, null, 2)}</pre>
        {Object.hasOwn(definition, 'default_value') && <><b>{t('config.default')}</b>
          <pre>{definition.defaultJSON ?? t('config.preciseBrowser')}</pre></>}
      </details></section>}
    {writable && <>
      <label>{t('config.effectiveUTC')}<input name="effective" {...operatorTimeInput} max="9999-12-31T23:59:59" step="1"
        onChange={() => setError(null)} /></label>
      <label>{t('config.scope')}<select aria-label={t('config.scope')} value={segmentId} disabled={!segments && !segmentId}
        onChange={(event) => { setSegmentId(event.target.value); setError(null); }}>
        <option value="">{t('config.allPlayers')}</option>
        {segmentId && !segment && <option value={segmentId} disabled>{t('config.segmentUnavailable', { id: segmentId })}</option>}
        {segments?.map(({ id }) => <option value={id} key={id}>{id}</option>)}
      </select></label>
      <label>{t(segmentId ? 'config.segmentRollout' : 'config.rollout')}
        <input name="rollout" type="number" min="1" max="100" defaultValue="100" required onChange={() => setError(null)} /></label>
      {segmentPage.loading && <small role="status">{t('config.loadingSegments')}</small>}
      {segmentPage.failure && <div className="button-row">
        <small role="alert">{t('config.segmentError')} {errorText(segmentPage.failure)}</small>
        <button type="button" className="secondary" onClick={segmentPage.refresh}>{t('common.retry')}</button>
      </div>}
      {currentDescription && <small>{currentDescription}</small>}
      <div className="config-value">
        {fields && <button type="button" className="secondary" disabled={!draft.fields && !editable}
          onClick={() => change({ raw, fields: draft.fields ? null : editable })}>
          {t(draft.fields ? 'config.editJSON' : 'config.editFields')}
        </button>}
        {fields && !draft.fields && !editable && <small>{t('config.keepRaw')}</small>}
        {draft.fields && fields ? fields.map(([name, field]) =>
          <FieldInput key={name} configKey={key} name={name} field={field} required={required.includes(name)} values={draft.fields} update={update} />) :
          <label>{t('config.json')}<textarea className="mono" rows="5" value={raw} required
            onChange={(event) => change({ raw: event.target.value, fields: null })} /></label>}
      </div>
      <div className="button-row">
        <button className="primary" disabled={!canPublish}>{t('config.publish')}</button>
        <button type="button" className="secondary" disabled={!/^[A-Za-z0-9_.-]{1,48}$/.test(key)}
          onClick={reset}>{t('config.reset')}</button>
      </div>
      {error && <div className="notice error config-error" role="alert">
        <p>{t(error.key)}</p>
        {error.diagnostic && <small className="mono">{error.diagnostic}</small>}
      </div>}
    </>}
  </form>;
}

export function OperatorConfigReleases({ writable, action, api, refreshKey }) {
  const { t, time, number } = useLocale();
  const readHistory = useCallback(async (path) => {
    const raw = await api(path, { responseType: 'text' });
    const releases = JSON.parse(raw);
    if (typeof JSON.rawJSON !== 'function') {
      return releases.map((release) => ({ ...release, valueText: JSON.stringify(release.value) }));
    }
    const exact = JSON.parse(raw, (_key, value, context) =>
      typeof value === 'number' ? JSON.rawJSON(context.source) : value);
    return releases.map((release, index) => ({ ...release, valueText: JSON.stringify(exact[index].value) }));
  }, [api]);
  const history = usePage(readHistory, configPath, refreshKey);
  const definitions = usePage(api, definitionsPath, refreshKey);
  const [loadedDefinitions, setLoadedDefinitions] = useState([]);
  useEffect(() => {
    if (definitions.data) setLoadedDefinitions(definitions.data);
  }, [definitions.data]);
  return <>
    <Card title={t('config.history')}>
      <PageStatus page={history} />
      {history.data && <Table headers={['config.key', 'config.revision', 'config.effectiveUTC', 'config.scope',
        'config.rollout', 'config.content'].map((key) => t(key))}
        empty={t('config.empty')} rows={history.data.map((release) => <tr key={release.id}>
          <td className="mono identifier">{release.key}</td><td className="mono">{release.id}</td>
          <td>{time(release.effective_at, true)}</td>
          <td>{release.reset ? t('config.allScopes') : release.segment_id
            ? <span className="mono identifier">{release.segment_id}</span> : t('config.allPlayers')}</td>
          <td>{release.reset ? '—' : t('config.percentage', { percent: number(release.rollout_percent) })}</td>
          <td className="message-body">{release.reset ? t('config.reset') : release.valueText}</td>
        </tr>)} />}
    </Card>
    <Card title={t(writable ? 'config.publishTitle' : 'config.registeredTitle')}>
      <PageStatus page={definitions} />
      <ConfigReleaseEditor definitions={definitions.data ?? loadedDefinitions} definitionsLoaded={Boolean(definitions.data)} writable={writable}
        action={action} api={api} refreshKey={refreshKey} changed={history.refresh} />
    </Card>
  </>;
}
