import React from 'react';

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
  if (value.length > maxNumberLength || !numberPattern.test(value)) throw new Error('请输入有效的 JSON 数字。');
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
    if (bounds.length === 0) throw new Error('请至少输入一个数值区间端点。');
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
      if (!index) throw new Error('请选择筛选索引。');
      return { group: condition.group, json: `{${conditionOptions(condition, index).join(',')}}` };
    });
    const order = filters.order.map(({ index, descending }) => {
      if (!definition(index)) throw new Error('请选择排序索引。');
      return { index, descending };
    });
    if (new Set(order.map(({ index }) => index)).size !== order.length) throw new Error('排序索引不能重复。');
    if (conditions.length + order.length === 0) throw new Error('请添加筛选条件或排序字段。');
    fields = [];
    for (const name of ['all', 'any']) {
      const group = conditions.filter((condition) => condition.group === name);
      if (group.length) fields.push(`"${name}":[${group.map(({ json }) => json).join(',')}]`);
    }
    if (order.length) fields.push(`"order":${JSON.stringify(order)}`);
  } else {
    const index = definition(filters.index);
    if (!index) throw new Error('请选择有效的存档索引。');
    fields = conditionOptions(filters, index);
  }
  return { collection, owner_id, query: (after) => `{${fields.join(',')}${after ? `,"after":${JSON.stringify(after)}` : ''}}` };
}

export function CollectionSelect({ value, onChange, collections, required = false }) {
  return <label>集合<select aria-label="集合" value={value} onChange={(event) => onChange(event.target.value)} required={required}>
    <option value="">{required ? '选择集合' : '全部集合'}</option>
    {collections.map(({ key }) => <option key={key} value={key}>{key}</option>)}
  </select></label>;
}

function ConditionInputs({ condition, definition, change }) {
  const numeric = definition.kind === 'number';
  return <>
    <label>索引条件<select value={condition.comparison} onChange={(event) => change({ comparison: event.target.value })}>
      <option value="">存在已索引的值</option><option value="exact">精确值</option>
      {numeric && <option value="range">数值区间</option>}
    </select></label>
    {condition.comparison === 'exact' && <label>索引值
      <input inputMode={numeric ? 'decimal' : undefined} value={condition.value} required={numeric}
        maxLength={numeric ? maxNumberLength : 256} onChange={(event) => change({ value: event.target.value })} />
    </label>}
    {condition.comparison === 'range' && <>
      <label>下限<input inputMode="decimal" value={condition.min} maxLength={maxNumberLength}
        onChange={(event) => change({ min: event.target.value })} /></label>
      <label>上限<input inputMode="decimal" value={condition.max} maxLength={maxNumberLength}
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
  return <label>{label}<select value={index} required onChange={(event) => onChange(event.target.value)}>
    <option value="">选择索引</option>
    {indexes.map(({ name }) => <option key={name} value={name}>{name}</option>)}
  </select></label>;
}

function CompoundFilters({ indexes, filters, change }) {
  const { conditions, order } = filters;
  const add = (field, row) => {
    const id = 1 + Math.max(0, ...filters[field].map((entry) => entry.id));
    change({ [field]: [...filters[field], { ...row, id }] });
  };
  return <div className="storage-query-builder">
    <fieldset>
      <legend>筛选条件</legend>
      {conditions.length > 0 && <p>满足全部必选条件。有备选条件时，至少满足一项备选条件。</p>}
      {conditions.map((condition, position) => {
        const definition = indexes.find(({ name }) => name === condition.index);
        const update = (fields) => change({ conditions: changeRow(conditions, position, fields) });
        return <div className="storage-fields" key={condition.id}>
          <label>条件组<select value={condition.group} onChange={(event) => update({ group: event.target.value })}>
            <option value="all">必选</option><option value="any">备选</option>
          </select></label>
          <IndexSelect label="筛选索引" index={condition.index} indexes={indexes}
            onChange={(index) => update({ index, ...conditionInputs })} />
          {definition && <ConditionInputs condition={condition} definition={definition} change={update} />}
          <button type="button" className="secondary" aria-label={`移除条件 ${position + 1}`}
            onClick={() => change({ conditions: removeRow(conditions, position) })}>移除</button>
        </div>;
      })}
      <button type="button" className="secondary" disabled={conditions.length >= maxConditions}
        onClick={() => add('conditions', { index: '', group: 'all', ...conditionInputs })}>添加条件</button>
    </fieldset>
    <fieldset>
      <legend>排序</legend>
      {order.length > 0 && <p>按字段顺序排序，缺少索引值的对象排在末尾。</p>}
      {order.map((sort, position) => {
        const update = (fields) => change({ order: changeRow(order, position, fields) });
        return <div className="storage-fields" key={sort.id}>
          <IndexSelect label={position === 0 ? '首要排序索引' : '次要排序索引'} index={sort.index} indexes={indexes}
            onChange={(index) => update({ index })} />
          <label>排序方向<select value={sort.descending ? 'desc' : 'asc'}
            onChange={(event) => update({ descending: event.target.value === 'desc' })}>
            <option value="asc">升序</option><option value="desc">降序</option>
          </select></label>
          <button type="button" className="secondary" aria-label={`移除排序 ${position + 1}`}
            onClick={() => change({ order: removeRow(order, position) })}>移除</button>
        </div>;
      })}
      <button type="button" className="secondary" disabled={order.length >= maxSorts || order.length >= indexes.length}
        onClick={() => add('order', { index: '', descending: false })}>添加排序</button>
    </fieldset>
  </div>;
}

export function StorageFilters({ filters, change, collections, onSearch, busy, systemAccess }) {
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
      <label>拥有者<input value={filters.owner_id} pattern={systemAccess ? `${keyPattern}|@system` : keyPattern} maxLength={64}
        onChange={(event) => change({ owner_id: event.target.value })} /></label>
      {indexes.length > 0 && <label>查询方式<select aria-label="查询方式" value={filters.index}
        onChange={(event) => change({ index: event.target.value, ...conditionInputs })}>
        <option value="">按对象键</option>
        {indexes.map(({ name }) => <option key={name} value={name}>索引 · {name}</option>)}
        <option value={compound}>组合筛选与排序</option>
      </select></label>}
      {index && <ConditionInputs condition={filters} definition={index} change={change} />}
      {!index && !combining && <label>对象键<input value={filters.key} pattern={keyPattern} maxLength={64}
        onChange={(event) => change({ key: event.target.value })} /></label>}
    </div>
    {combining && <CompoundFilters indexes={indexes} filters={filters} change={change} />}
    <div className="button-row"><button className="primary" disabled={busy}>查询存档</button>
      {definition && <details className="storage-collection"><summary>集合权限与索引</summary>
        <p>{definition.public_read ? '玩家可公开读取' : '玩家按账号读取'} · {definition.client_writable ? '玩家可写' : '仅服务端可写'}</p>
        {indexes.map(({ name, path, kind }) =>
          <p key={name}><span className="mono">{name} · {path}</span> · {kind === 'number' ? '数值' : '字符串'}</p>)}
      </details>}
    </div>
  </form>;
}
