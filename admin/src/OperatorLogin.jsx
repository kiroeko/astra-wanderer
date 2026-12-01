import React, { useState } from 'react';
import { CircleAlert, Compass, ShieldCheck } from 'lucide-react';
import { LanguageSelect, useLocale } from './i18n/LocaleProvider.jsx';

export function Brand() {
  const { t } = useLocale();
  return <div className="brand"><div className="brand-mark"><Compass size={25} /></div><div><b>Astra Wanderer</b><span>{t('app.brand')}</span></div></div>;
}

export function Login({ login, requestPasswordReset, resetPassword, resetOperatorPassword, redeemOperatorInvitation, beginEnrollment, confirmEnrollment, finishEnrollment }) {
  const { t, errorText } = useLocale();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [recovery, setRecovery] = useState('');
  const [changed, setChanged] = useState('');
  const [needsCode, setNeedsCode] = useState(false);
  const [enrollment, setEnrollment] = useState(null);
  const [confirmed, setConfirmed] = useState(null);

  async function submit(event) {
    event.preventDefault();
    const values = new FormData(event.currentTarget);
    setBusy(true);
    setError('');
    const identifier = String(values.get('identifier')).trim();
    const password = String(values.get('password'));
    try {
      if (event.nativeEvent.submitter?.value === 'enroll') setEnrollment(await beginEnrollment(identifier, password));
      else await login(identifier, password, String(values.get('code') ?? '').trim());
    } catch (failure) {
      if (failure.code === 'mfa_required') setNeedsCode(true);
      if (failure.code === 'operator_password_change_required') setRecovery('operator');
      setError(failure);
    }
    finally { setBusy(false); }
  }

  function closeRecovery() { setRecovery(''); setError(''); setNeedsCode(false); }
  function finishRecovery() {
    closeRecovery();
    setChanged(recovery === 'invite' ? 'auth.invited' : 'auth.resetDone');
  }

  async function confirm(event) {
    event.preventDefault();
    const code = String(new FormData(event.currentTarget).get('code')).trim();
    setBusy(true);
    setError('');
    try {
      setConfirmed(await confirmEnrollment(enrollment.challenge, code));
      setEnrollment(null);
    } catch (failure) { setError(failure); }
    finally { setBusy(false); }
  }

  return <main className="login-page">
    <div className="login-side"><Brand /><div className="login-compass" aria-hidden="true"><Compass strokeWidth={0.75} /></div></div>
    <section className="login-content"><div className="login-language"><LanguageSelect /></div>{confirmed ? <section className="login-form">
      <h1>{t("auth.keepCodes")}</h1>
      <p>{t("auth.recoveryHelp")}</p>
      <pre>{confirmed.recovery_codes.join('\n')}</pre>
      <button className="primary" onClick={() => finishEnrollment(confirmed.session)}>{t("auth.recoverySaved")}</button>
    </section> : enrollment ? <form className="login-form" onSubmit={confirm}>
      <h1>{t("auth.enroll")}</h1>
      <p>{t("auth.enrollHelp")}</p>
      <p><code>{enrollment.secret}</code></p>
      <label>{t("auth.authenticatorCode")}<input name="code" inputMode="numeric" autoComplete="one-time-code" pattern="[0-9]{6}" required /></label>
      {error && <p className="notice error" role="alert"><CircleAlert size={17} />{errorText(error)}</p>}
      <button className="primary" disabled={busy}>{t("auth.enrollConfirm")}</button>
      <button type="button" className="secondary" disabled={busy} onClick={() => { setEnrollment(null); setError(''); }}>{t("auth.back")}</button>
    </form> : recovery ? <PasswordRecovery key={recovery} invitation={recovery === 'invite'} request={recovery === 'email' ? requestPasswordReset : null}
      reset={recovery === 'invite' ? redeemOperatorInvitation : recovery === 'email' ? resetPassword : resetOperatorPassword} close={closeRecovery} finish={finishRecovery}
      switchToOperator={() => setRecovery('operator')} /> : <form className="login-form" onSubmit={submit}>
      <div className="login-icon"><ShieldCheck size={25} /></div><h1>{t("auth.signIn")}</h1>
      {changed && <p className="notice success" role="status">{t(changed)}</p>}
      <label>{t("auth.username")}<input name="identifier" type="text" autoComplete="username" autoCapitalize="none" spellCheck={false}
        maxLength={32} required onChange={() => setNeedsCode(false)} /></label>
      <label>{t("auth.password")}<input name="password" type="password" autoComplete="current-password" required /></label>
      {needsCode && <label>{t("auth.authenticatorOrRecovery")}<input name="code" autoComplete="one-time-code" required /></label>}
      {error && <p className="notice error" role="alert"><CircleAlert size={17} />{errorText(error)}</p>}
      <button className="primary" disabled={busy}>{busy ? t('auth.signingIn') : t('auth.login')}</button>
      {!needsCode && <button className="secondary" value="enroll" disabled={busy}>{t("auth.enroll")}</button>}
      <button type="button" className="secondary" disabled={busy}
        onClick={() => { setError(''); setChanged(''); setRecovery('email'); }}>{t("auth.recover")}</button>
      <button type="button" className="secondary" disabled={busy}
        onClick={() => { setError(''); setChanged(''); setRecovery('invite'); }}>{t("auth.redeem")}</button>
    </form>}</section>
  </main>;
}

function PasswordRecovery({ invitation, request, reset, close, finish, switchToOperator }) {
  const { t, errorText } = useLocale();
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState(null);
  async function submit(event, action) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    setBusy(true);
    setNotice(null);
    try { await action(form); }
    catch (error) { setNotice({ error }); }
    finally { setBusy(false); }
  }
  return <div className="login-form">
    <h1>{invitation ? t('auth.redeem') : request ? t('auth.emailReset') : t('auth.adminReset')}</h1>
    {request && <form className="recovery-fields" onSubmit={(event) => submit(event, async (fields) => {
      await request(String(fields.get('username')).trim());
      setNotice({ key: 'auth.resetSent' });
    })}>
      <label>{t("auth.username")}<input name="username" maxLength={32} autoComplete="username" required /></label>
      <button className="secondary" disabled={busy}>{t("auth.sendCode")}</button>
    </form>}
    <form className="recovery-fields" onSubmit={(event) => submit(event, async (fields) => {
      await reset(String(fields.get('code')).trim(), String(fields.get('password')));
      finish();
    })}>
      <label>{invitation ? t('auth.inviteCode') : request ? t('auth.emailCode') : t('auth.adminCode')}<input name="code" autoComplete="one-time-code" maxLength="43" required /></label>
      <label>{t("auth.newPassword")}<input name="password" type="password" autoComplete="new-password" minLength="12" maxLength="256" required /></label>
      {notice && <p className={`notice ${notice.error ? 'error' : 'success'}`} role={notice.error ? 'alert' : 'status'}>{notice.error ? errorText(notice.error) : t(notice.key)}</p>}
      <button className="primary" disabled={busy}>{invitation ? t('auth.createAccount') : t('auth.resetPassword')}</button>
    </form>
    {request && <button type="button" className="secondary" disabled={busy} onClick={switchToOperator}>{t("auth.adminReset")}</button>}
    <button type="button" className="secondary" disabled={busy} onClick={close}>{t("auth.back")}</button>
  </div>;
}
