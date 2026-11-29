import React from 'react';
import { useLocale } from './i18n/LocaleProvider.jsx';

const compound = '@compound';
const conditionInputs = { comparison: '', value: '', min: '', max: '' };
const emptyCompound = { conditions: [], order: [] };
const maxConditions = 8;
const maxSorts = 2;
const numberPattern = /^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$/;
const maxNumberLength = 1040;
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
export const emptyFilters = { collection: '', owner_id: '', key: '', index: '', ...conditionInputs, ...emptyCompound };

function numericOperand(input) {
  const value = input.trim();
  if (value.length > maxNumberLength || !numberPattern.test(value)) throw new Error('storage.query.invalidNumber');
  return value;
}

// JSON.stringify coerces JavaScript numbers to double precision. Keep validated
// numeric operands as JSON tokens while escaping names, strings and cursors.
function conditionOptions(condition, definition) {
  const fields = [`"index":${JSON.stringify(definition.name)}`];
  if (condition.comparison === 'exact') {
    const value = definition.kind === 'number' ? numericOperand(condition.value) : JSON.stringify(condition.value);
    fields.push(`"value":${value}`);
  } else if (condition.comparison === 'range') {
    const bounds = ['min', 'max'].filter((key) => condition[key].trim() !== '');
    if (bounds.length === 0) throw new Error('storage.query.missingBounds');
    for (const key of bounds) fields.push(`"${key}":${numericOperand(condition[key])}`);
  }
  return fields;
}

export function searchOptions(filters, indexes) {
  const { collection } = filters;
  const owner_id = filters.owner_id.trim();
  if (!filters.index) return { collection, owner_id, key: filters.key.trim() };

  const definition = (name) => indexes.find((index) => index.name === name);
  let fields;
  if (filters.index === compound) {
    const conditions = filters.conditions.map((condition) => {
      const index = definition(condition.index);
      if (!index) throw new Error('storage.query.missingFilterIndex');
      return { group: condition.group, json: `{${conditionOptions(condition, index).join(',')}}` };
    });
    const order = filters.order.map(({ index, descending }) => {
      if (!definition(index)) throw new Error('storage.query.missingSortIndex');
      return { index, descending };
    });
    if (new Set(order.map(({ index }) => index)).size !== order.length) throw new Error('storage.query.sortDuplicate');
    if (conditions.length + order.length === 0) throw new Error('storage.query.missingCompound');
    fields = [];
    for (const name of ['all', 'any']) {
      const group = conditions.filter((condition) => condition.group === name);
      if (group.length) fields.push(`"${name}":[${group.map(({ json }) => json).join(',')}]`);
    }
    if (order.length) fields.push(`"order":${JSON.stringify(order)}`);
  } else {
    const index = definition(filters.index);
    if (!index) throw new Error('storage.query.invalidIndex');
    fields = conditionOptions(filters, index);
  }
  return { collection, owner_id, query: (after) => `{${fields.join(',')}${after ? `,"after":${JSON.stringify(after)}` : ''}}` };
}

export function CollectionSelect({ value, onChange, collections, required = false }) {
  const { t } = useLocale();
  return <label>{t('storage.collection')}<select aria-label={t('storage.collection')} value={value} onChange={(event) => onChange(event.target.value)} required={required}>
    <option value="">{t(required ? 'storage.chooseCollection' : 'storage.allCollections')}</option>
    {collections.map(({ key }) => <option key={key} value={key}>{key}</option>)}
  </select></label>;
}

function ConditionInputs({ condition, definition, change }) {
  const { t } = useLocale();
  const numeric = definition.kind === 'number';
  return <>
    <label>{t('storage.query.comparison')}<select aria-label={t('storage.query.comparison')} value={condition.comparison} onChange={(event) => change({ comparison: event.target.value })}>
      <option value="">{t('storage.query.exists')}</option><option value="exact">{t('storage.query.exact')}</option>
      {numeric && <option value="range">{t('storage.query.range')}</option>}
    </select></label>
    {condition.comparison === 'exact' && <label>{t('storage.query.value')}
      <input inputMode={numeric ? 'decimal' : undefined} value={condition.value} required={numeric}
        maxLength={numeric ? maxNumberLength : 256} onChange={(event) => change({ value: event.target.value })} />
    </label>}
    {condition.comparison === 'range' && <>
      <label>{t('storage.query.minimum')}<input inputMode="decimal" value={condition.min} maxLength={maxNumberLength}
        onChange={(event) => change({ min: event.target.value })} /></label>
      <label>{t('storage.query.maximum')}<input inputMode="decimal" value={condition.max} maxLength={maxNumberLength}
        onChange={(event) => change({ max: event.target.value })} /></label>
    </>}
  </>;
}

function changeRow(rows, position, updates) {
  return rows.map((row, index) => index === position ? { ...row, ...updates } : row);
}

function removeRow(rows, position) {
  return rows.filter((_row, index) => index !== position);
}

function IndexSelect({ label, index, indexes, onChange }) {
  const { t } = useLocale();
  return <label>{label}<select aria-label={label} value={index} required onChange={(event) => onChange(event.target.value)}>
    <option value="">{t('storage.query.chooseIndex')}</option>
    {indexes.map(({ name }) => <option key={name} value={name}>{name}</option>)}
  </select></label>;
}

function CompoundFilters({ indexes, filters, change }) {
  const { t } = useLocale();
  const { conditions, order } = filters;
  const add = (field, row) => {
    const id = 1 + Math.max(0, ...filters[field].map((entry) => entry.id));
    change({ [field]: [...filters[field], { ...row, id }] });
  };
  return <div className="storage-query-builder">
    <fieldset>
      <legend>{t('storage.query.conditions')}</legend>
      {conditions.length > 0 && <p>{t('storage.query.conditionsHelp')}</p>}
      {conditions.map((condition, position) => {
        const definition = indexes.find(({ name }) => name === condition.index);
        const update = (fields) => change({ conditions: changeRow(conditions, position, fields) });
        return <div className="storage-fields" key={condition.id}>
          <label>{t('storage.query.group')}<select aria-label={t('storage.query.group')} value={condition.group} onChange={(event) => update({ group: event.target.value })}>
            <option value="all">{t('storage.query.all')}</option><option value="any">{t('storage.query.any')}</option>
          </select></label>
          <IndexSelect label={t('storage.query.filterIndex')} index={condition.index} indexes={indexes}
            onChange={(index) => update({ index, ...conditionInputs })} />
          {definition && <ConditionInputs condition={condition} definition={definition} change={update} />}
          <button type="button" className="secondary" aria-label={t('storage.query.removeCondition', { position: position + 1 })}
            onClick={() => change({ conditions: removeRow(conditions, position) })}>{t('storage.query.remove')}</button>
        </div>;
      })}
      <button type="button" className="secondary" disabled={conditions.length >= maxConditions}
        onClick={() => add('conditions', { index: '', group: 'all', ...conditionInputs })}>{t('storage.query.addCondition')}</button>
    </fieldset>
    <fieldset>
      <legend>{t('storage.query.sort')}</legend>
      {order.length > 0 && <p>{t('storage.query.sortHelp')}</p>}
      {order.map((sort, position) => {
        const update = (fields) => change({ order: changeRow(order, position, fields) });
        return <div className="storage-fields" key={sort.id}>
          <IndexSelect label={t(position === 0 ? 'storage.query.primarySort' : 'storage.query.secondarySort')} index={sort.index} indexes={indexes}
            onChange={(index) => update({ index })} />
          <label>{t('storage.query.sortOrder')}<select aria-label={t('storage.query.sortOrder')} value={sort.descending ? 'desc' : 'asc'}
            onChange={(event) => update({ descending: event.target.value === 'desc' })}>
            <option value="asc">{t('storage.query.asc')}</option><option value="desc">{t('storage.query.desc')}</option>
          </select></label>
          <button type="button" className="secondary" aria-label={t('storage.query.removeSort', { position: position + 1 })}
            onClick={() => change({ order: removeRow(order, position) })}>{t('storage.query.remove')}</button>
        </div>;
      })}
      <button type="button" className="secondary" disabled={order.length >= maxSorts || order.length >= indexes.length}
        onClick={() => add('order', { index: '', descending: false })}>{t('storage.query.addSort')}</button>
    </fieldset>
  </div>;
}

export function StorageFilters({ filters, change, collections, onSearch, busy, systemAccess }) {
  const { t } = useLocale();
  const definition = collections.find(({ key }) => key === filters.collection);
  const indexes = definition?.indexes ?? [];
  const index = indexes.find(({ name }) => name === filters.index);
  const combining = filters.index === compound;
  return <form className="storage-filters" onSubmit={(event) => {
    event.preventDefault();
    onSearch(indexes);
  }}>
    <div className="storage-fields">
      <CollectionSelect value={filters.collection} collections={collections}
        onChange={(collection) => change({ collection, index: '', ...conditionInputs, ...emptyCompound })} />
      <label>{t('storage.owner')}<input value={filters.owner_id} pattern={systemAccess ? `${keyPattern}|@system` : keyPattern} maxLength={64}
        onChange={(event) => change({ owner_id: event.target.value })} /></label>
      {indexes.length > 0 && <label>{t('storage.query.method')}<select aria-label={t('storage.query.method')} value={filters.index}
        onChange={(event) => change({ index: event.target.value, ...conditionInputs })}>
        <option value="">{t('storage.query.byKey')}</option>
        {indexes.map(({ name }) => <option key={name} value={name}>{t('storage.query.byIndex', { name })}</option>)}
        <option value={compound}>{t('storage.query.compound')}</option>
      </select></label>}
      {index && <ConditionInputs condition={filters} definition={index} change={change} />}
      {!index && !combining && <label>{t('storage.key')}<input value={filters.key} pattern={keyPattern} maxLength={64}
        onChange={(event) => change({ key: event.target.value })} /></label>}
    </div>
    {combining && <CompoundFilters indexes={indexes} filters={filters} change={change} />}
    <div className="button-row"><button className="primary" disabled={busy}>{t('storage.search')}</button>
      {definition && <details className="storage-collection"><summary>{t('storage.query.collectionDetails')}</summary>
        <p>{t(definition.public_read ? 'storage.query.publicRead' : 'storage.query.accountRead')} · {t(definition.client_writable ? 'storage.query.playerWrite' : 'storage.query.serverWrite')}</p>
        {indexes.map(({ name, path, kind }) =>
          <p key={name}><span className="mono">{name} · {path}</span> · {t(kind === 'number' ? 'storage.query.numeric' : 'storage.query.string')}</p>)}
      </details>}
    </div>
  </form>;
}
