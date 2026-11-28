import React, { useState } from 'react';
import { usePage } from './OperatorUI.jsx';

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

function fieldHint(field) {
  return [field.description, field.minimum != null && `最小值 ${field.minimum}`,
    field.maximum != null && `最大值 ${field.maximum}`, field.minLength != null && `最短 ${field.minLength} 个字符`,
    field.maxLength != null && `最长 ${field.maxLength} 个字符`].filter(Boolean).join(' · ');
}

function FieldInput({ name, field, required, values, update }) {
  const included = required || Object.hasOwn(values, name);
  const value = Object.hasOwn(values, name) ? values[name] : '';
  const title = field.title || name;
  const hint = fieldHint(field);
  return <div className="config-field">
    {!required && <label className="config-include"><input type="checkbox" checked={included}
      onChange={(e) => update(name, e.target.checked ? (field.type === 'boolean' ? 'false' : '') : undefined)} />
      填写 {title}</label>}
    <label>{title}{required && '（必填）'}
      {field.type === 'boolean' ? <select disabled={!included} value={value} required={included}
        onChange={(e) => update(name, e.target.value)}><option value="">请选择</option>
        <option value="true">是</option><option value="false">否</option></select> :
        <input disabled={!included} type={field.type === 'string' ? 'text' : 'number'} value={value}
          min={field.minimum} max={field.maximum} step={field.type === 'integer' ? 1 : 'any'}
          required={included && (field.type !== 'string' || !Object.hasOwn(values, name) || field.minLength > 0)}
          onChange={(e) => update(name, e.target.value)} />}
    </label>{hint && <small>{hint}</small>}
  </div>;
}

export function ConfigReleaseEditor({ definitions, writable, action, api, refreshKey }) {
  const [selected, select] = useState('');
  const [customKey, setCustomKey] = useState('');
  const [drafts, setDrafts] = useState(new Map());
  const [error, setError] = useState('');
  const [segmentId, setSegmentId] = useState('');
  const segmentPage = usePage(api, writable ? '/v1/admin/config-segments' : null, refreshKey);
  const segments = segmentPage.data?.segments;
  const segment = segments?.find(({ id }) => id === segmentId);
  const canPublish = !segmentId || Boolean(segment);
  const key = selected || customKey.trim();
  const definition = definitions.find((item) => item.key === key);
  const fields = selected ? simpleFields(definition?.schema) : null;
  const seed = (selected && definition?.defaultJSON) || '{}';
  const draft = drafts.get(selected) ?? { raw: seed, fields: readFields(seed, fields) };
  const raw = draft.fields && fields ? writeFields(draft.fields, fields) : draft.raw;
  const editable = readFields(raw, fields);
  const required = definition?.schema?.required ?? [];
  function change(next) {
    setDrafts((previous) => new Map(previous).set(selected, next));
    setError('');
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
    } catch { setError('配置需要有效的 JSON 对象。请检查字段值或切换到 JSON 编辑。'); return; }
    const form = new FormData(event.currentTarget);
    const rollout = Number(form.get('rollout'));
    const time = form.get('effective');
    const metadata = JSON.stringify({ key, effective_at: time ? new Date(time).toISOString() : null,
      rollout_percent: rollout, ...(segmentId ? { segment_id: segmentId } : {}) });
    // Embed the validated JSON text itself; parsing and re-stringifying would round large values.
    action({ title: '发布配置', target: `${key} · ${segmentId ? `分群 ${segmentId}` : '全服'} · 覆盖 ${rollout}%`,
      path: '/v1/admin/configs', method: 'POST',
      requestKey: crypto.randomUUID(), rawBody: `${metadata.slice(0, -1)},"value":${raw}}` });
  }
  return <form className="season-form config-editor" onSubmit={publish}>
    <label>配置键<select aria-label="配置键" value={selected} onChange={(e) => { select(e.target.value); setError(''); }}>
      <option value="">{writable ? '自定义配置键' : '选择已注册配置'}</option>
      {definitions.map((item) => <option key={item.key} value={item.key}>{item.key}{item.schema.title && ` · ${item.schema.title}`}</option>)}
    </select></label>
    {!selected && writable && <label>自定义键<input maxLength="48" pattern="[A-Za-z0-9_.\u002d]+" required
      value={customKey} onChange={(e) => { setCustomKey(e.target.value); setError(''); }} /></label>}
    {definition && <section className="config-schema">{definition.schema.description && <p>{definition.schema.description}</p>}
      <details><summary>查看字段规则与默认值</summary><pre>{definition.schemaJSON ?? JSON.stringify(definition.schema, null, 2)}</pre>
        {Object.hasOwn(definition, 'default_value') && <><b>默认值</b><pre>{definition.defaultJSON ?? '请使用支持无损 JSON 数字的浏览器查看默认值。'}</pre></>}
      </details></section>}
    {writable && <>
      <label>生效时间<input name="effective" type="datetime-local" /></label>
      <label>发布范围<select value={segmentId} disabled={!segments && !segmentId}
        onChange={(e) => { setSegmentId(e.target.value); setError(''); }}>
        <option value="">全服</option>
        {segmentId && !segment && <option value={segmentId} disabled>{segmentId} · 分群不可用</option>}
        {segments?.map(({ id }) => <option value={id} key={id}>{id}</option>)}
      </select></label>
      <label>{segmentId ? '分群内覆盖比例 (%)' : '覆盖比例 (%)'}
        <input name="rollout" type="number" min="1" max="100" defaultValue="100" required /></label>
      {segmentPage.loading && <small role="status">正在读取分群…</small>}
      {segmentPage.error && <div className="button-row">
        <small role="alert">分群目录暂不可用。{segmentPage.error}</small>
        <button type="button" className="secondary" onClick={segmentPage.refresh}>重试</button>
      </div>}
      {segment?.description && <small>{segment.description}</small>}
      <div className="config-value">
        {fields && <button type="button" className="secondary" disabled={!draft.fields && !editable}
          onClick={() => change({ raw, fields: draft.fields ? null : editable })}>{draft.fields ? '编辑 JSON' : '按字段编辑'}</button>}
        {fields && !draft.fields && !editable && <small>当前内容请在 JSON 中编辑，以保留原有字段和数值。</small>}
        {draft.fields && fields ? fields.map(([name, field]) =>
          <FieldInput key={name} name={name} field={field} required={required.includes(name)} values={draft.fields} update={update} />) :
          <label>JSON 配置<textarea className="mono" rows="5" value={raw} required
            onChange={(e) => change({ raw: e.target.value, fields: null })} /></label>}
      </div>
      <div className="modal-actions"><button className="primary" disabled={!canPublish}>发布配置</button>
        <button type="button" className="secondary" disabled={!/^[A-Za-z0-9_.-]{1,48}$/.test(key)}
          onClick={() => action({ title: '恢复配置默认值', target: `${key} 的全服和分群版本将停止生效，包含尚未生效的发布。历史记录会保留。`,
            path: `/v1/admin/configs/${encodeURIComponent(key)}`, method: 'DELETE', requestKey: crypto.randomUUID() })}>恢复默认</button></div>
      {error && <span role="alert">{error}</span>}
    </>}
  </form>;
}
