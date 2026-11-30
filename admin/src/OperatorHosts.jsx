import React, { useEffect, useState } from 'react';
import { Badge, Card, Table } from './OperatorUI.jsx';
import { HostCPUProfile } from './HostCPUProfile.jsx';
import { modeLabel } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

const encoded = encodeURIComponent;

function useNodeView(api, path, interval = 0) {
  const [nodes, setNodes] = useState([]);
  const [selected, setSelected] = useState('');
  const [result, setResult] = useState(null);
  const [error, setError] = useState('');
  const [refresh, setRefresh] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    let timer;
    setError('');
    const query = selected ? `?node=${encoded(selected)}` : '';
    async function load() {
      try {
        const options = { signal: controller.signal };
        const [hosts, snapshot] = await Promise.all([api(`${path}/nodes`, options), api(`${path}${query}`, options)]);
        if (controller.signal.aborted) return;
        setNodes(hosts);
        setResult({ selected, snapshot });
        setError('');
      } catch (failure) { if (!controller.signal.aborted) setError(failure); }
      finally { if (!controller.signal.aborted && interval) timer = setTimeout(load, interval); }
    }
    load();
    return () => { controller.abort(); clearTimeout(timer); };
  }, [api, path, interval, selected, refresh]);

  const report = result?.selected === selected ? result.snapshot : null;
  return { nodes, report, error, selected, setSelected, reload: () => setRefresh((value) => value + 1) };
}

function NodeViewControls({ view }) {
  const { t } = useLocale();
  return <div className="button-row">
    <select aria-label={t('host.inspect')} value={view.selected} onChange={(event) => view.setSelected(event.target.value)}>
      <option value="">{t('host.entry')}</option>{view.nodes.map((node) => <option key={node.id} value={node.id}>
        {node.id} · {t(`app.node.${node.role}`)}</option>)}
    </select><button className="secondary" onClick={view.reload}>{t('app.reload')}</button>
  </div>;
}

function NodeIdentity({ node }) {
  const { t } = useLocale();
  return <div className="button-row"><strong>{node.id}</strong><Badge>{t(`app.node.${node.role}`)}</Badge></div>;
}

export function HostResources({ api, canPlace, canProfile, action, refreshKey }) {
  const { t, number, time, errorText } = useLocale();
  const view = useNodeView(api, '/v1/admin/host/resources', 2500);
  const { report, error } = view;
  const profileNode = view.selected || report?.node.id;
  const mib = (bytes) => bytes == null ? '—' : `${number(rounded(bytes / 1_048_576))} MiB`;
  return <><Card title={t('nav.host-resources')} action={<NodeViewControls view={view} />}>
    {error ? <p className="details notice error" role="alert">{errorText(error)}</p> : report ? <div className="details">
      <NodeIdentity node={report.node} /><small>{t('host.sampled', { time: time(report.sampled_at, true) })}</small>
      <h3>{t('host.process')}</h3><dl className="key-values">
        <div><dt>PID</dt><dd>{report.process.pid}</dd></div>
        {report.node.role !== 'matchmaker' && <div><dt>{t('host.udpConnections')}</dt><dd>{number(report.transport_connections)}</dd></div>}
        <div><dt>{t('host.processCPU')}</dt><dd>{percent(number, report.process.cpu_percent)}</dd></div>
        <div><dt>{t('host.residentMemory')}</dt><dd>{mib(report.process.working_set_bytes)}</dd></div>
      </dl>
      <h3>{t('host.system')}</h3><dl className="key-values">
        <div><dt>{t('host.systemCPU')}</dt><dd>{percent(number, report.system.cpu_percent)}</dd></div>
        <div><dt>{t('host.cores')}</dt><dd>{number(report.logical_cpus)}</dd></div>
        <div><dt>{t('host.totalMemory')}</dt><dd>{mib(report.system.memory?.total_bytes)}</dd></div>
        <div><dt>{t('host.availableMemory')}</dt><dd>{mib(report.system.memory?.available_bytes)}</dd></div>
      </dl>
    </div> : <p className="details" role="status">{t('common.loading')}</p>}
  </Card>
  {canProfile && profileNode && <HostCPUProfile key={`${view.selected}/${profileNode}`} node={profileNode} api={api} action={action} />}
  <HostPlacement api={api} writable={canPlace} action={action} refreshKey={refreshKey} /></>;
}

const rounded = (value) => Number(value.toFixed(1));
const percent = (number, value) => value == null ? '—' : `${number(rounded(value))}%`;
const queueDuration = ({ t, number }, seconds) => seconds == null ? '—' : seconds < 1
  ? `${number(Math.round(seconds * 1000))} ms` : t('host.seconds', { value: number(rounded(seconds)) });

function QueueLatency({ latency }) {
  const locale = useLocale();
  return <><span className="mono">{[latency.p50_seconds, latency.p95_seconds, latency.p99_seconds]
    .map((value) => queueDuration(locale, value)).join(' / ')}</span>
    <small>{locale.t('host.samples', { value: locale.number(latency.samples) })}</small></>;
}

function HostMeasurements({ headers, entries, empty }) {
  const { t } = useLocale();
  return <>
    <div className="host-metric-table"><Table headers={headers} empty={empty} rows={entries.map(({ key, fields }) =>
      <tr key={key}>{fields.map((field, index) => <td key={headers[index]}>{field}</td>)}</tr>)} /></div>
    <div className="host-metric-cards details">
      {entries.length ? entries.map(({ key, fields }) => <section key={key}>
        <h3>{fields[0]}</h3>
        <dl>{fields.slice(1).map((field, index) => <div key={headers[index + 1]}>
          <dt>{headers[index + 1]}</dt><dd>{field}</dd>
        </div>)}</dl>
      </section>) : <p>{empty ?? t('common.empty')}</p>}
    </div>
  </>;
}

export function MatchQueues({ api }) {
  const locale = useLocale();
  const { t, errorText, number } = locale;
  const view = useNodeView(api, '/v1/admin/matchmaking/queues', 5000);
  const { report, error } = view;
  const headers = ['host.mode', 'host.queueWaiting', 'host.queueAssigning', 'host.queueOldest', 'host.queueMatch', 'host.queueCancel'];
  return <Card title={t('nav.match-queues')} action={<NodeViewControls view={view} />}>
    {error ? <p className="details notice error" role="alert">{errorText(error)}</p> : report ? <>
      <div className="details"><NodeIdentity node={report.node} />
        <p>{t('host.queueScope', { value: number(report.window_seconds / 60) })}</p></div>
      <HostMeasurements headers={headers.map((key) => t(key))} empty={t('host.queueEmpty')}
        entries={report.queues.map((queue) => ({ key: queue.mode, fields: [
          modeLabel(t, queue.mode), number(queue.queued_groups), number(queue.in_flight_groups),
          queueDuration(locale, queue.oldest_queue_seconds),
          <QueueLatency latency={queue.match_wait} />, <QueueLatency latency={queue.cancel_latency} />,
        ] }))} />
    </> : <p className="details" role="status">{t('common.loading')}</p>}
  </Card>;
}

const placementPath = '/v1/admin/host/placement';

function PlacementStatus({ host }) {
  const { t } = useLocale();
  const reasons = [
    host.draining && ['red', 'app.nodeDraining'],
    host.paused && ['amber', 'host.placementPaused'],
    host.overloaded && ['amber', 'host.placementOverloaded'],
    host.rooms >= host.room_limit && ['amber', 'host.placementRoomsFull'],
    host.connections >= host.connection_limit && ['amber', 'host.placementConnectionsFull'],
    !host.modes?.length && ['amber', 'host.placementNoModes'],
  ].filter(Boolean);
  return <div className="placement-status">{reasons.length
    ? reasons.map(([tone, key]) => <Badge key={key} tone={tone}>{t(key)}</Badge>)
    : <Badge tone="green">{t('host.placementReady')}</Badge>}</div>;
}

function HostPlacement({ api, writable, action, refreshKey }) {
  const { t, number, time, errorText } = useLocale();
  const [snapshot, setSnapshot] = useState(null);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [revision, setRevision] = useState(0);
  const reload = () => setRevision((value) => value + 1);

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError('');
    api(placementPath).then((report) => {
      if (active) setSnapshot(report);
    }).catch((failure) => {
      if (active) setError(failure);
    }).finally(() => {
      if (active) setLoading(false);
    });
    return () => { active = false; };
  }, [api, revision, refreshKey]);

  function toggle(host) {
    const paused = !host.paused;
    const id = host.node.id;
    action({ title: { key: paused ? 'host.pausePlacement' : 'host.resumePlacement' },
      target: { key: paused ? 'host.pauseEffect' : 'host.resumeEffect', values: { id } },
      path: `${placementPath}/${encoded(id)}`, method: 'PUT', body: { paused },
      onSuccess: () => {
        reload();
        return { key: paused ? 'host.placementWasPaused' : 'host.placementWasResumed', values: { id } };
      },
    });
  }

  const headers = ['room.host', 'host.placementStatus', 'host.placementRoomCount', 'host.placementConnections', 'host.cpuMemory', 'host.leaseEnds'];
  if (writable) headers.push('common.actions');
  return <Card title={t('host.placement')} action={<button className="secondary" disabled={loading} onClick={reload}>{t('app.reload')}</button>}>
    <div aria-busy={loading}>
      {error ? <div className="details"><p className="notice error" role="alert">{errorText(error)}</p></div>
        : !snapshot ? <p className="details" role="status">{t('common.loading')}</p>
        : !snapshot.cluster ? <p className="details">{t('host.standalone')}</p>
        : <Table headers={headers.map((key) => t(key))} empty={t('host.placementEmpty')} rows={snapshot.hosts.map((host) =>
          <tr key={host.node.id}>
            <td className="placement-host"><strong>{host.node.id}</strong><small>{t(`app.node.${host.node.role}`)} · {host.region || t('host.noRegion')}</small>
              {host.modes?.length > 0 && <small>{host.modes.join(', ')}</small>}
              {Object.keys(host.mode_fingerprints ?? {}).length > 0 && <details>
                <summary>{t('host.modeFingerprints')}</summary>
                <dl>{Object.entries(host.mode_fingerprints).sort(([left], [right]) => left.localeCompare(right))
                  .map(([mode, fingerprint]) => <React.Fragment key={mode}>
                    <dt>{mode}</dt><dd className="mono">{fingerprint}</dd>
                  </React.Fragment>)}</dl>
              </details>}</td>
            <td><PlacementStatus host={host} /></td>
            <td className="mono">{number(host.rooms)} / {number(host.room_limit)}</td>
            <td className="mono">{number(host.connections)} / {number(host.connection_limit)}</td>
            <td className="mono">{percent(number, host.cpu_percent)} / {percent(number, host.memory_percent)}</td>
            <td><time className="mono" dateTime={host.lease_until}>{time(host.lease_until, true)}</time></td>
            {writable && <td>{host.draining ? '—' : <button className="secondary" disabled={loading}
              aria-label={t(host.paused ? 'host.resumeHost' : 'host.pauseHost', { id: host.node.id })} onClick={() => toggle(host)}>
              {t(host.paused ? 'host.resumePlacement' : 'host.pausePlacement')}</button>}</td>}
          </tr>)} />}
    </div>
  </Card>;
}

export function HostConfig({ api }) {
  const { t, errorText, number } = useLocale();
  const view = useNodeView(api, '/v1/admin/host/config');
  const { report, error } = view;
  const network = report?.network;
  const waitStages = (report?.modes ?? []).flatMap((mode) =>
    (mode.matchmaking_wait_stages ?? []).map((stage) => ({ mode: mode.key, ...stage })));

  const basics = report && [
    ['source', t(`host.source.${report.source}`)],
    ['version', report.format_version],
    ['httpListen', report.http.bind], ['httpTLS', report.http.tls],
    ['headerTimeout', report.http.read_header_timeout], ['readTimeout', report.http.read_timeout],
    ['writeTimeout', report.http.write_timeout], ['idleTimeout', report.http.idle_timeout],
    ['headerLimit', report.http.max_header_bytes], ['publicHTTP', report.node.api],
    ...(network ? [
      ['udpListen', report.udp_bind], ['publicUDP', report.node.udp],
      ['pollInterval', network.poll_interval], ['joinTimeout', network.join_timeout],
      ['roomLimit', network.max_rooms], ['connectionLimit', network.max_connections],
      ['pollLimit', network.max_messages_per_poll], ['messageLimit', network.receive_quota.messages_per_second],
      ['receiveBytesLimit', network.receive_quota.bytes_per_second],
      ['drainTimeout', report.drain_timeout], ['rewardTimeout', report.reward_commit_timeout], ['journalLimit', report.effect_journal_capacity],
    ] : []),
    ['databaseMaxConnections', report.database_max_connections], ['databaseMaxIdleConnections', report.database_max_idle_connections],
    ['databaseIdleTime', report.database_max_idle_time], ['databaseLifetime', report.database_max_lifetime],
    ['cluster', report.features.cluster], ['operatorMFA', report.features.operator_mfa], ['passwordRecovery', report.features.password_recovery],
    ['guestAuth', report.features.guest_auth], ['emailVerification', report.features.email_verification],
    ['platforms', report.features.providers?.join(', ') || '—'],
    ...(network && report.features.cluster ? [
      ['placementRegion', report.placement.region || t('host.noRegion')],
      ['placementCPU', report.placement.max_cpu_percent ? percent(number, report.placement.max_cpu_percent) : false],
      ['placementMemory', report.placement.max_memory_percent ? percent(number, report.placement.max_memory_percent) : false],
    ] : []),
  ];
  const setting = (value) => typeof value === 'boolean' ? t(value ? 'host.enabled' : 'host.disabled') :
    typeof value === 'number' ? number(value) : value ?? '—';
  const modes = ['mode', 'simulation', 'movement', 'snapshots', 'records', 'projections', 'playerActors', 'rewind', 'recording'];
  const stages = ['mode', 'waitSeconds', 'targetPlayers', 'levelGap'];
  return <><Card title={t('nav.host-config')} action={<NodeViewControls view={view} />}>
    {error ? <p className="details notice error" role="alert">{errorText(error)}</p> : report ? <div className="details">
      <NodeIdentity node={report.node} /><dl className="key-values">{basics.map(([name, value]) => <div key={name}>
        <dt>{t(`host.${name}`)}</dt><dd>{setting(value)}</dd>
      </div>)}</dl>
    </div> : <p className="details" role="status">{t('common.loading')}</p>}
  </Card>{report?.release && <Card title={t('host.verifiedRelease')}>
    <div className="details"><dl className="key-values">
      <div><dt>{t('host.releaseName')}</dt><dd>{report.release.release}</dd></div>
      <div><dt>{t('host.releaseProtocol')}</dt><dd>{number(report.release.protocol_version)}</dd></div>
      <div><dt>{t('host.releaseServer')}</dt><dd className="mono break-value">{report.release.server_sha256}</dd></div>
      {report.release.native_sha256 && <div><dt>{t('host.releaseNative')}</dt><dd className="mono break-value">{report.release.native_sha256}</dd></div>}
      <div><dt>{t('host.releaseClients')}</dt><dd className="mono break-value">{report.release.client_manifests.map((digest) => <div key={digest}>{digest}</div>)}</dd></div>
    </dl></div>
  </Card>}{network && <Card title={t('host.modeBudget')}><HostMeasurements headers={modes.map((key) => t(`host.${key}`))}
    entries={report.modes.map((mode) => ({ key: mode.key, fields: [
      modeLabel(t, mode.key), number(mode.simulation_hz), number(Number(mode.move_hz.toFixed(2))), number(Number(mode.snapshot_hz.toFixed(2))),
      mode.record_interval_ticks === 0 ? t('host.manual') : number(Number(mode.record_hz.toPrecision(4))),
      mode.record_projection_interval_ticks === 0 ? t('host.withRecords') : number(Number(mode.record_projection_hz.toPrecision(4))),
      number(mode.max_players) + ' / ' + number(mode.max_actors), number(mode.rewind_ticks), setting(mode.recording),
    ] }))} /></Card>}
    {waitStages.length > 0 && <Card title={t('host.waitStages')}><Table headers={stages.map((key) => t(`host.${key}`))}
      rows={waitStages.map((stage) => <tr key={`${stage.mode}/${stage.after_seconds}`}><td>{stage.mode}</td>
        <td>{number(stage.after_seconds)}</td><td>{stage.preferred_players ? number(stage.preferred_players) : t('host.minimumPlayers')}</td>
        <td>{stage.max_level_gap == null ? t('host.unlimited') : number(stage.max_level_gap)}</td></tr>)} /></Card>}</>;
}

