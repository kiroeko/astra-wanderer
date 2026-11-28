import React from 'react';
import { Badge, Card, roleLevel, Table } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

export const staffPath = '/v1/admin/staff';
export const invitationPath = staffPath + '/invitations';

function StaffFactor({ member }) {
  const { t } = useLocale();
  return <>
    <Badge tone={member.mfa_enabled ? 'green' : member.mfa_required ? 'amber' : 'neutral'}>
      {t(member.mfa_enabled ? 'staff.factorEnrolled' : member.mfa_required ? 'staff.factorPending' : 'staff.factorDisabled')}
    </Badge>
    {member.mfa_required && member.mfa_enabled && <small>{t('staff.factorRequired')}</small>}
    {member.password_reset_pending && <small>{t('staff.passwordResetPending')}</small>}
  </>;
}

function StaffActions({ member, ownId, canManageFactors, action }) {
  const { t } = useLocale();
  if (member.id === ownId || member.role === 'admin') return null;
  const id = encodeURIComponent(member.id);
  const target = member.username || member.display_name;
  const factorPath = '/v1/admin/accounts/' + id + '/mfa';
  function setRequirement() {
    const required = !member.mfa_required;
    action({
      title: { key: required ? 'staff.requireFactor' : 'staff.removeRequirement' },
      target: { key: required ? 'staff.requireEffect' : 'staff.removeRequirementEffect', values: { target } },
      path: factorPath, method: 'PATCH', body: { required },
    });
  }
  return <div className="button-row">
    {canManageFactors && <>
      <button className="secondary" onClick={setRequirement}>
        {t(member.mfa_required ? 'staff.removeRequirement' : 'staff.requireFactor')}
      </button>
      {member.mfa_enabled && <button className="danger" onClick={() => action({
        title: { key: 'staff.resetFactor' }, target: { key: 'staff.resetFactorEffect', values: { target } },
        path: factorPath, method: 'DELETE', destructive: true,
      })}>{t('staff.resetFactor')}</button>}
    </>}
    <button className="danger" onClick={() => action({
      title: { key: 'staff.remove' }, target: { key: 'staff.removeEffect', values: { target } },
      path: staffPath + '/' + id, method: 'DELETE', destructive: true,
    })}>{t('staff.remove')}</button>
  </div>;
}

export function StaffPanel({ members, invites, templates, ownId, canManageFactors, action, more }) {
  const { t, time } = useLocale();
  function issue(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const username = String(fields.get('username')).trim();
    const email = String(fields.get('email')).trim();
    action({ title: { key: 'staff.issue' }, target: email ? username + ' · ' + email : username, path: invitationPath,
      method: 'POST', showInvitationCode: true,
      body: { username, email: email || undefined, display_name: String(fields.get('display_name')).trim(), role: fields.get('role'),
        template: String(fields.get('template')).trim() || undefined, mfa_required: fields.has('mfa') } });
  }
  return <>
    <Card title={t('staff.issue')}><form className="season-form" onSubmit={issue}>
      <label>{t('staff.username')}<input name="username" autoCapitalize="none" spellCheck={false} minLength={3} maxLength={32}
        pattern="[A-Za-z0-9_.\u002d]+" title={t('staff.usernameHint')} required /></label>
      <label>{t('staff.email')}<input name="email" type="email" maxLength={254} /></label>
      <label>{t('staff.displayName')}<input name="display_name" maxLength="32" required /></label>
      <label>{t('staff.role')}<select name="role">
        <option value="moderator">{t('role.moderator')}</option><option value="operator">{t('role.operator')}</option>
      </select></label>
      <label>{t('staff.templateKey')}<input name="template" list="staff-acl-keys" maxLength="48" /></label>
      <datalist id="staff-acl-keys">{templates.map((template) => <option key={template.key} value={template.key}>{template.name}</option>)}</datalist>
      <label>{t('staff.requireFactor')}<input name="mfa" type="checkbox" /></label>
      <button className="primary">{t('staff.issue')}</button>
    </form></Card>
    <Card title={t('staff.pendingInvitations')}>
      <Table headers={['invitedAccount', 'role', 'expires', 'actions'].map((key) => t('staff.' + key))}
        rows={invites.invitations.map((invite) => <tr key={invite.id}>
          <td><b>{invite.username}</b>{invite.email && <small>{invite.email}</small>}</td>
          <td>{roleLevel[invite.role] === undefined ? invite.role : t('role.' + invite.role)}</td>
          <td>{time(invite.expires_at)}</td><td><button className="danger" onClick={() => action({
            title: { key: 'staff.revokeInvitation' }, target: invite.username,
            path: invitationPath + '/' + encodeURIComponent(invite.id), method: 'DELETE', destructive: true,
          })}>{t('staff.revokeInvitation')}</button></td>
        </tr>)} />
      {invites.next && <div className="details"><button className="secondary" onClick={() => more('invitations')}>{t('staff.moreInvitations')}</button></div>}
    </Card>
    <Card title={t('nav.staff')}>
      <Table headers={['account', 'role', 'template', 'factor', 'actions'].map((key) => t('staff.' + key))}
        rows={members.staff.map((member) => <tr key={member.id}>
          <td><b>{member.display_name}</b>{member.username && <small>{member.username}</small>}{member.email && <small>{member.email}</small>}</td>
          <td>{roleLevel[member.role] === undefined ? member.role : t('role.' + member.role)}</td>
          <td>{member.acl_template || t('staff.defaultRoleTemplate')}</td>
          <td><StaffFactor member={member} /></td>
          <td><StaffActions member={member} ownId={ownId} canManageFactors={canManageFactors} action={action} /></td>
        </tr>)} />
      {members.next && <div className="details"><button className="secondary" onClick={() => more('staff')}>{t('staff.moreMembers')}</button></div>}
    </Card>
  </>;
}
