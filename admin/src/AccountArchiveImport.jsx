import React, { useRef, useState } from 'react';
import { Card } from './OperatorUI.jsx';
import { hasMessage } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

const maxArchiveBytes = 40 * 1024 * 1024;
const archiveRequestTimeout = 50_000;
const previewCounts = ['characters', 'storage_objects', 'save_slots', 'wallets', 'items'];

function archiveBody(archive, metadata = {}) {
  const fields = JSON.stringify(metadata);
  return `{"archive":${archive}${fields.length > 2 ? `,${fields.slice(1, -1)}` : ''}}`;
}

function archiveAmounts({ characters, storage_objects, save_slots }, number) {
  const amount = (kind, count) => ({
    key: 'accountArchive.amount.' + kind + (count === 1 ? '.one' : '.other'),
    values: { count: number(count) },
  });
  return { characters: amount('characters', characters), objects: amount('storage_objects', storage_objects),
    slots: amount('save_slots', save_slots) };
}

function archiveErrorKey(error, account) {
  if (error.status === 413) return 'accountArchive.tooLarge';
  if (error.status === 422) return 'accountArchive.incompatible';
  if (error.status === 400) return 'accountArchive.invalidRequest';
  if (error.code === 'account_import_active') return 'accountArchive.activeTarget';
  if (error.status === 409) return account
    ? 'accountArchive.restoreConflict'
    : 'accountArchive.createConflict';
}

export function AccountArchiveImport({ accountsPath, account, api, action, onClose, onImported }) {
  const { t, number, errorText, locale } = useLocale();
  const [file, setFile] = useState(null);
  const [previewing, setPreviewing] = useState(false);
  const [prepared, setPrepared] = useState(null);
  const [error, setError] = useState(null);
  const filePicker = useRef(null);
  const lastIntent = useRef(null);

  function sectionNames(names) {
    return new Intl.ListFormat(locale).format(names.map((name) => {
      const key = 'accountArchive.section.' + name;
      return hasMessage(key) ? t(key) : name;
    }));
  }

  async function previewFile(event) {
    event.preventDefault();
    if (!file || previewing) return;
    if (file.size > maxArchiveBytes) {
      setError({ key: 'accountArchive.tooLarge' });
      return;
    }
    setPreviewing(true);
    setPrepared(null);
    setError(null);
    try {
      let archive;
      try {
        archive = new TextDecoder('utf-8', { fatal: true }).decode(await file.arrayBuffer());
        const parsed = JSON.parse(archive);
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error();
      } catch {
        setError({ key: 'accountArchive.invalidFile' });
        return;
      }
      // The parse only checks the JSON boundary. Retain the original numeric literals in both requests.
      const preview = await api(`${accountsPath}/import/preview`, {
        method: 'POST', rawBody: archiveBody(archive), timeoutMs: archiveRequestTimeout,
      });
      setPrepared({ archive, preview });
    } catch (failure) {
      setError({ key: archiveErrorKey(failure, account), failure });
    } finally {
      setPreviewing(false);
    }
  }

  function submit(event) {
    event.preventDefault();
    if (!prepared || previewing) return;
    setError(null);
    const fields = new FormData(event.currentTarget);
    const reason = String(fields.get('reason') ?? '').trim();
    if (!reason || [...reason].length > 160) {
      setError({ key: 'account.invalidReason' });
      return;
    }
    let destination;
    if (account) {
      const confirmed = String(fields.get('confirm_account_id') ?? '').trim();
      if (confirmed !== account.id) {
        setError({ key: 'accountArchive.confirmMismatch' });
        return;
      }
      destination = { confirm_account_id: confirmed };
    } else {
      const email = String(fields.get('email') ?? '').trim();
      const password = String(fields.get('password') ?? '');
      const passwordBytes = new TextEncoder().encode(password).length;
      if (!email || passwordBytes < 12 || passwordBytes > 256) {
        setError({ key: 'accountArchive.invalidCredentials' });
        return;
      }
      destination = { email, password };
    }
    const metadata = { reason, ...destination };
    const intent = JSON.stringify(metadata);
    if (lastIntent.current?.intent !== intent) {
      lastIntent.current = { intent, key: crypto.randomUUID() };
    }

    const { archive, preview } = prepared;
    action({
      title: { key: account ? 'account.restoreArchive' : 'account.newFromArchive' },
      target: account
        ? { key: 'accountArchive.restoreTarget', values: { name: account.display_name, id: account.id } }
        : { key: 'accountArchive.createTarget', values: { email: destination.email, name: preview.display_name,
          ...archiveAmounts(preview, number) } },
      method: 'POST',
      path: account ? `${accountsPath}/${encodeURIComponent(account.id)}/import` : `${accountsPath}/import`,
      requestKey: lastIntent.current.key,
      rawBody: archiveBody(archive, metadata),
      timeoutMs: archiveRequestTimeout,
      destructive: Boolean(account),
      onSuccess: (receipt) => {
        onImported(receipt.account_id, preview.display_name);
        const characters = Object.keys(receipt.characters ?? {}).length;
        return { key: 'accountArchive.imported', values: { id: receipt.account_id,
          ...archiveAmounts({ ...receipt, characters }, number) } };
      },
      onError: (failure) => {
        const key = archiveErrorKey(failure, account);
        if (!key) return false;
        setError({ key });
        return true;
      },
    });
  }

  return <Card title={t(account ? 'account.restoreArchive' : 'account.newFromArchive')}
    action={<button className="secondary" onClick={onClose}>{t('common.close')}</button>}>
    <div className="details account-editor">
      {account && <p>{t('accountArchive.destination', { name: account.display_name })}
        {' '}<span className="mono identifier">{account.id}</span></p>}
      <form className="inline-form" onSubmit={previewFile}>
        <input ref={filePicker} type="file" hidden aria-label={t('accountArchive.file')} accept=".json,application/json"
          disabled={previewing}
          onChange={(event) => {
            setFile(event.currentTarget.files?.[0] ?? null);
            setPrepared(null);
            setError(null);
            lastIntent.current = null;
          }} />
        <button type="button" className="secondary" disabled={previewing} autoFocus onClick={() => filePicker.current.click()}>
          {t('accountArchive.chooseFile')}
        </button>
        {file && <span className="identifier" role="status">{file.name}</span>}
        <button className="secondary" disabled={!file || previewing}>
          {t(previewing ? 'accountArchive.validating' : 'accountArchive.preview')}
        </button>
      </form>
      {prepared && <>
        <dl className="key-values">
          <div><dt>{t('accountArchive.source')}</dt><dd>{prepared.preview.display_name}
            {' '}<span className="mono identifier">{prepared.preview.source_account_id}</span></dd></div>
          {previewCounts.map((name) => <div key={name}>
            <dt>{t('accountArchive.count.' + name)}</dt><dd>{number(prepared.preview[name])}</dd>
          </div>)}
          {prepared.preview.game_sections?.length > 0 && <div>
            <dt>{t('accountArchive.restoreSections')}</dt><dd>{sectionNames(prepared.preview.game_sections)}</dd>
          </div>}
          {prepared.preview.skipped?.length > 0 && <div>
            <dt>{t('accountArchive.referenceSections')}</dt><dd>{sectionNames(prepared.preview.skipped)}</dd>
          </div>}
        </dl>
        {account && <p>{t('accountArchive.replaceSaves')}</p>}
        <form className="inline-form" onSubmit={submit}>
          {account ? <label>{t('accountArchive.confirmAccount')}<input name="confirm_account_id" maxLength={64}
            autoComplete="off" spellCheck={false} required /></label> : <>
            <label>{t('accountArchive.loginEmail')}<input name="email" type="email" maxLength={254} autoComplete="off" required /></label>
            <label>{t('accountArchive.initialPassword')}
              <input name="password" type="password" maxLength={256} autoComplete="new-password" required /></label>
          </>}
          <label>{t('account.reason')}<input name="reason" maxLength={320} required /></label>
          <button className={account ? 'danger' : 'primary'}>
            {t(account ? 'accountArchive.reviewRestore' : 'accountArchive.reviewCreate')}
          </button>
        </form>
      </>}
      {error && <p className="notice error" role="alert">{error.key ? t(error.key) : errorText(error.failure)}</p>}
    </div>
  </Card>;
}
