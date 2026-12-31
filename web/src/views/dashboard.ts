// Dashboard: system status, counts, scheduler, health checks, jobs.

import { apiDelete, apiGet, apiPost, type Collection, type Job } from '../api';
import {
  badge,
  card,
  confirmModal,
  errorBox,
  fmtBytes,
  fmtDate,
  fmtDuration,
  fmtInterval,
  fmtRelative,
  fmtUptime,
  h,
  kv,
  loadingBox,
  mount,
  openModal,
  pageHeader,
  pre,
  statusBadge,
  table,
  toast,
  toastError,
} from '../dom';
import { isAdmin } from '../session';
import type { HealthResponse, SystemStatus } from '../types';

const COMMANDS: { name: string; label: string; adminOnly: boolean; hint?: string }[] = [
  { name: 'SearchMissing', label: 'Search missing', adminOnly: false, hint: 'Automatic scan of monitored series' },
  { name: 'RSSSync', label: 'RSS sync', adminOnly: false },
  { name: 'ImportScan', label: 'Import scan', adminOnly: false },
  { name: 'QueueSync', label: 'Queue sync', adminOnly: false },
  { name: 'RefreshSeries', label: 'Refresh series', adminOnly: true },
  { name: 'NewReleases', label: 'New releases', adminOnly: true },
  { name: 'HealthCheck', label: 'Health check', adminOnly: true },
  { name: 'Backup', label: 'Backup', adminOnly: true },
];

export function dashboardView(): HTMLElement {
  const root = h('div', { class: 'view-body' });

  const load = async () => {
    mount(root, loadingBox('Loading dashboard…'));
    try {
      const [status, health, jobs] = await Promise.all([
        apiGet<SystemStatus>('/system/status'),
        apiGet<HealthResponse>('/system/health'),
        apiGet<Collection<Job>>('/command', { page_size: 10 }),
      ]);
      mount(root, renderDashboard(status, health, jobs.items ?? [], load));
    } catch (err) {
      mount(root, errorBox(err, load));
    }
  };

  void load();
  return root;
}

function renderDashboard(status: SystemStatus, health: HealthResponse, jobs: Job[], reload: () => void): HTMLElement {
  const counts = status.counts ?? {};
  const countCards: [string, string, string][] = [
    ['series', 'Series', '#/series'],
    ['monitored_series', 'Monitored series', '#/series'],
    ['books', 'Books', '#/series'],
    ['files', 'Files', '#/wanted'],
    ['queue', 'Queue rows', '#/queue'],
    ['history', 'History rows', '#/history'],
    ['blocklist', 'Blocklisted', '#/settings'],
    ['jobs_queued', 'Jobs queued', '#/'],
    ['jobs_running', 'Jobs running', '#/'],
  ];

  const statusCard = card(
    'Server',
    h(
      'div',
      { class: 'kv-grid' },
      kv('Health', statusBadge(status.health?.status ?? health.status)),
      kv('Version', status.version + (status.commit ? ` (${status.commit})` : '')),
      kv('Uptime', fmtUptime(status.uptime_ms)),
      kv('Started', fmtDate(status.started_at)),
      kv('Platform', `${status.os}/${status.arch}`),
      kv('Backend', status.backend),
      kv('Config file', status.config_file),
      kv('Build date', status.build_date),
    ),
  );

  const dbCard = card(
    'Database',
    h(
      'div',
      { class: 'kv-grid' },
      kv('OK', status.database.ok ? badge('ok', 'ok') : badge('error', 'error')),
      kv('Schema version', status.database.schema_version),
      kv('Size', fmtBytes(status.database.size_bytes)),
      kv('WAL active', status.database.wal ? 'yes' : 'no'),
      kv('Path', status.database.path),
    ),
  );

  const authCard = card(
    'Auth',
    h(
      'div',
      { class: 'kv-grid' },
      kv('Mode', status.auth.mode),
      kv('Users', status.auth.users),
      kv('API keys', status.auth.api_keys),
    ),
  );

  const healthCard = card(
    'Health',
    h(
      'div',
      { class: 'kv-grid' },
      kv('Status', statusBadge(health.status)),
      kv('Checked', fmtDate(health.checked_at)),
      kv('Errors', (health.checks ?? []).filter((c) => c.status === 'error').length || (status.health?.errors?.length ?? 0)),
      kv('Warnings', (health.checks ?? []).filter((c) => c.status === 'warning').length || (status.health?.warnings?.length ?? 0)),
    ),
    status.health?.errors?.length
      ? h('div', { class: 'alert alert-error' }, status.health.errors.join('; '))
      : null,
    status.health?.warnings?.length
      ? h('div', { class: 'alert alert-warn' }, status.health.warnings.join('; '))
      : null,
  );

  const checksTable = health.checks?.length
    ? table(
        ['Check', 'Status', 'Message', 'Elapsed', 'Required'],
        health.checks.map((c) => [
          c.name,
          statusBadge(c.status),
          c.message || '—',
          fmtDuration(c.elapsed_ms),
          c.required ? 'yes' : 'no',
        ]),
      )
    : h('p', { class: 'muted' }, 'No health checks returned (health endpoint returned the unauthenticated form?).');

  const schedulerJobs = status.scheduler?.jobs ?? [];
  const schedulerTable = table(
    ['Job', 'Interval', 'Last run', 'Next run', ''],
    schedulerJobs.map((j) => [
      j.name,
      fmtInterval(j.interval_seconds),
      j.last_run_at ? h('span', { title: fmtDate(j.last_run_at) }, fmtRelative(j.last_run_at)) : 'never',
      j.next_run_at ? h('span', { title: fmtDate(j.next_run_at) }, fmtDate(j.next_run_at)) : '—',
      h(
        'button',
        {
          class: 'btn btn-sm',
          onClick: async () => {
            try {
              const job = await apiPost<Job>('/command', { name: j.name, args: {} });
              toast(job.deduplicated ? `${j.name} already queued (#${job.id})` : `Queued ${j.name} (#${job.id})`, 'ok');
              reload();
            } catch (err) {
              toastError(err, 'Command failed');
            }
          },
        },
        'Run now',
      ),
    ]),
  );

  const cmdButtons = COMMANDS.filter((c) => !c.adminOnly || isAdmin()).map((c) => {
    const btn = h('button', { class: 'btn', title: c.hint ?? '' }, c.label) as HTMLButtonElement;
    btn.addEventListener('click', async () => {
      btn.disabled = true;
      const old = btn.textContent;
      btn.textContent = 'Queuing…';
      try {
        const job = await apiPost<Job>('/command', { name: c.name, args: {} });
        toast(job.deduplicated ? `${c.name} already queued (#${job.id})` : `Queued ${c.name} (#${job.id})`, 'ok');
        reload();
      } catch (err) {
        toastError(err, `${c.name} failed`);
        btn.disabled = false;
        btn.textContent = old;
      }
    });
    return btn;
  });

  const jobsTable = table(
    ['#', 'Name', 'Status', 'Trigger', 'Started', 'Duration', 'Message', ''],
    jobs.map((j) => [
      String(j.id),
      j.name,
      statusBadge(j.status),
      j.trigger ?? '—',
      j.started_at ? h('span', { title: fmtDate(j.started_at) }, fmtRelative(j.started_at)) : '—',
      fmtDuration(j.duration_ms),
      h('span', { class: 'truncate', title: j.message ?? '' }, j.message || '—'),
      h(
        'div',
        { class: 'row-actions' },
        h('button', { class: 'btn btn-sm', onClick: () => showJob(j.id, reload) }, 'View'),
      ),
    ]),
    { empty: 'No jobs yet.' },
  );

  return h(
    'div',
    null,
    pageHeader(
      'Dashboard',
      `${status.version} · ${status.os}/${status.arch}`,
      h('button', { class: 'btn', onClick: reload }, 'Refresh'),
    ),
    h(
      'div',
      { class: 'grid grid-4' },
      healthCard,
      statusCard,
      dbCard,
      authCard,
    ),
    card(
      'Counts',
      h(
        'div',
        { class: 'counts' },
        ...countCards.map(([key, label, href]) =>
          h(
            'a',
            { class: 'count-card', href },
            h('span', { class: 'count-num' }, String(counts[key] ?? 0)),
            h('span', { class: 'count-label' }, label),
          ),
        ),
      ),
    ),
    h('div', { class: 'grid grid-2' },
      card(
        'Health checks',
        checksTable,
      ),
      card(
        'Commands',
        h('p', { class: 'muted' }, 'Run a job now (POST /command).'),
        h('div', { class: 'btn-row' }, ...cmdButtons),
      ),
    ),
    card(
      `Scheduler ${status.scheduler?.enabled ? '' : '(disabled)'}`,
      status.scheduler?.enabled
        ? schedulerTable
        : h('p', { class: 'muted' }, 'Scheduler is disabled (scheduler.enabled=false or --no-scheduler). Jobs can still be run manually.'),
    ),
    card(
      'Recent jobs',
      jobsTable,
    ),
  );
}

async function showJob(id: number, reload: () => void): Promise<void> {
  let job: Job;
  try {
    job = await apiGet<Job>(`/command/${id}`);
  } catch (err) {
    toastError(err);
    return;
  }
  const active = job.status === 'queued' || job.status === 'running';
  const body = h(
    'div',
    { class: 'stack' },
    h(
      'div',
      { class: 'kv-grid' },
      kv('ID', job.id),
      kv('Name', job.name),
      kv('Status', statusBadge(job.status)),
      kv('Trigger', job.trigger),
      kv('Series ID', job.series_id ?? '—'),
      kv('Book ID', job.book_id ?? '—'),
      kv('Attempts', `${job.attempts ?? 0} / ${job.max_attempts ?? '—'}`),
      kv('Scheduled', fmtDate(job.scheduled_for)),
      kv('Started', fmtDate(job.started_at)),
      kv('Finished', fmtDate(job.finished_at)),
      kv('Duration', fmtDuration(job.duration_ms)),
      kv('Message', job.message || '—'),
    ),
    h('h3', null, 'Args'),
    pre(job.args ?? {}),
    h('h3', null, 'Result'),
    pre(job.result ?? {}),
    h('h3', null, 'Log'),
    h('pre', { class: 'pre pre-log' }, job.log || '(empty)'),
    h(
      'div',
      { class: 'modal-actions' },
      active && isAdmin()
        ? h(
            'button',
            {
              class: 'btn btn-danger',
              onClick: async () => {
                const yes = await confirmModal('Cancel job', `Cancel job #${job.id} (${job.name})?`, 'Cancel job', true);
                if (!yes) return;
                try {
                  await apiDelete(`/command/${job.id}`);
                  toast('Job cancelled', 'ok');
                  handle.close();
                  reload();
                } catch (err) {
                  toastError(err, 'Cancel failed');
                }
              },
            },
            'Cancel job',
          )
        : null,
      h('button', { class: 'btn', onClick: () => handle.close() }, 'Close'),
    ),
  );
  const handle = openModal(`Job #${job.id} — ${job.name}`, body, { wide: true });
}
