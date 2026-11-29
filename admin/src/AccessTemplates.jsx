import React, { useState } from 'react';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { hasMessage } from './i18n/catalog.js';
import { Card, Table } from './OperatorUI.jsx';

export const templatesPath = '/v1/admin/acl/templates';

export function AccessTemplates({ page, action, more }) {
  const { t, number } = useLocale();
  const [selected, setSelected] = useState('');
  const [loading, setLoading] = useState(false);
  const current = page.templates.find((item) => item.key === selected);

  function save(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const key = String(fields.get('key')).trim();
    action({ title: { key: current ? 'acl.update' : 'acl.create' }, target: key,
      path: current ? `${templatesPath}/${encodeURIComponent(key)}` : templatesPath,
      method: current ? 'PUT' : 'POST',
      body: { key, name: String(fields.get('name')).trim(), description: String(fields.get('description')).trim(),
        permissions: fields.getAll('permission'), revision: current?.revision } });
  }

  async function loadMore() {
    setLoading(true);
    try { await more(); } finally { setLoading(false); }
  }

  return <>
    <Card title={t('nav.acl')} action={<button className="secondary" onClick={() => setSelected('')}>{t('acl.new')}</button>}>
      <Table headers={['acl.template', 'acl.description', 'acl.permissionCount', 'common.actions'].map((key) => t(key))}
        empty={t('common.empty')} rows={page.templates.map((item) => <tr key={item.key}>
          <td><b>{item.name}</b><small>{item.key}</small></td><td>{item.description || '—'}</td>
          <td>{number(item.permissions.length)}</td>
          <td><button className="secondary" onClick={() => setSelected(item.key)}>{t('acl.edit')}</button></td>
        </tr>)} />
      {page.next && <div className="details"><button className="secondary" disabled={loading} onClick={loadMore}>
        {t(loading ? 'common.loading' : 'acl.more')}</button></div>}
    </Card>
    <Card title={current ? t('acl.editNamed', { name: current.name }) : t('acl.create')}>
      <form className="details" key={current ? `${current.key}:${current.revision}` : 'new'} onSubmit={save}>
        <div className="inline-form">
          <label>{t('acl.key')}<input name="key" maxLength="48" pattern="[A-Za-z0-9_.\u002d]+" readOnly={Boolean(current)} defaultValue={current?.key} required /></label>
          <label>{t('acl.name')}<input name="name" maxLength="32" defaultValue={current?.name} required /></label>
          <label>{t('acl.description')}<input name="description" maxLength="256" defaultValue={current?.description} /></label>
        </div>
        <fieldset className="permission-list"><legend>{t('acl.available')}</legend>{page.rules.map((rule) => {
          const label = 'permission.' + rule.key;
          return <label key={rule.key}>
            <input name="permission" type="checkbox" value={rule.key} defaultChecked={current?.permissions.includes(rule.key)} />
            <span>{hasMessage(label) ? t(label) : rule.key}</span>
            <small>{t('acl.minimum', { role: t('role.' + rule.minimum) })}</small>
          </label>;
        })}</fieldset>
        <div className="button-row"><button className="primary">{t('acl.save')}</button>{current &&
          <button className="danger" type="button" onClick={() => action({ title: { key: 'acl.delete' }, target: current.name,
            path: `${templatesPath}/${encodeURIComponent(current.key)}?revision=${encodeURIComponent(current.revision)}`,
            method: 'DELETE' })}>{t('acl.delete')}</button>}</div>
      </form>
    </Card>
  </>;
}
