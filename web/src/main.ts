import './styles.css';
import { h, loadingBox, mount, errorBox, toast } from './dom';
import { matchRoute, parseHash, type RouteContext, type RouteDef } from './router';
import { currentMe, isAdmin, loadMe, logout, setCurrentMe } from './session';
import { loginView } from './views/login';
import { dashboardView } from './views/dashboard';
import { seriesDetailView, seriesListView } from './views/series';
import { bookDetailView } from './views/book';
import { searchView } from './views/search';
import { queueView } from './views/queue';
import { historyView } from './views/history';
import { wantedView } from './views/wanted';
import { calendarView } from './views/calendar';
import { notificationsView } from './views/notifications';
import { settingsView } from './views/settings';
import { loansView } from './views/loans';
import { holdsView } from './views/holds';
import { requestsView } from './views/requests';

const routes: RouteDef[] = [
  { pattern: '/', handler: () => dashboardView() },
  { pattern: '/requests', handler: () => requestsView() },
  { pattern: '/series', handler: (ctx) => seriesListView(ctx) },
  { pattern: '/series/:id', handler: (ctx) => seriesDetailView(ctx) },
  { pattern: '/book/:id', handler: (ctx) => bookDetailView(ctx) },
  { pattern: '/search', handler: (ctx) => searchView(ctx) },
  { pattern: '/queue', handler: (ctx) => queueView(ctx) },
  { pattern: '/history', handler: (ctx) => historyView(ctx) },
  { pattern: '/wanted', handler: (ctx) => wantedView(ctx) },
  { pattern: '/wanted/:tab', handler: (ctx) => wantedView(ctx) },
  { pattern: '/calendar', handler: (ctx) => calendarView(ctx) },
  { pattern: '/loans', handler: () => loansView() },
  { pattern: '/holds', handler: () => holdsView() },
  { pattern: '/notifications', handler: (ctx) => notificationsView(ctx) },
  { pattern: '/settings', handler: (ctx) => settingsView(ctx) },
  { pattern: '/settings/:tab', handler: (ctx) => settingsView(ctx) },
];

const NAV: { href: string; path: string; label: string; adminOnly?: boolean }[] = [
  { href: '#/', path: '/', label: 'Dashboard' },
  { href: '#/requests', path: '/requests', label: 'Requests' },
  { href: '#/series', path: '/series', label: 'Series' },
  { href: '#/search', path: '/search', label: 'Search' },
  { href: '#/queue', path: '/queue', label: 'Queue' },
  { href: '#/history', path: '/history', label: 'History' },
  { href: '#/wanted', path: '/wanted', label: 'Wanted' },
  { href: '#/calendar', path: '/calendar', label: 'Calendar' },
  { href: '#/loans', path: '/loans', label: 'Loans' },
  { href: '#/holds', path: '/holds', label: 'Holds' },
  { href: '#/notifications', path: '/notifications', label: 'Notifications' },
  { href: '#/settings', path: '/settings', label: 'Settings', adminOnly: true },
];

const app = document.getElementById('app') as HTMLElement;
let viewEl: HTMLElement | null = null;
let navLinks: { el: HTMLElement; path: string }[] = [];
let routeSeq = 0;
let booted = false;

function showLogin(): void {
  viewEl = null;
  navLinks = [];
  mount(app, loginView(() => { void boot(); }));
}

function buildShell(): void {
  navLinks = [];
  const nav = h('nav', { class: 'nav' });
  for (const item of NAV) {
    if (item.adminOnly && !isAdmin()) continue;
    const a = h('a', { class: 'nav-link', href: item.href }, item.label);
    nav.appendChild(a);
    navLinks.push({ el: a, path: item.path });
  }
  const me = currentMe;
  const foot = h(
    'div',
    { class: 'side-foot' },
    h(
      'div',
      { class: 'user-line' },
      h('span', { class: 'user-name' }, me?.user.username ?? '—'),
      h('span', { class: 'badge badge-accent' }, me?.user.role ?? '—'),
    ),
    h('div', { class: 'muted small' }, `${me?.auth_kind === 'apikey' ? 'API key' : 'session'} auth`),
    h(
      'button',
      {
        class: 'btn btn-sm btn-block',
        onClick: async () => {
          await logout();
          toast('Signed out', 'ok');
          showLogin();
        },
      },
      'Sign out',
    ),
  );
  const sidebar = h(
    'aside',
    { class: 'sidebar' },
    h('a', { class: 'brand', href: '#/' }, h('span', { class: 'brand-mark' }, '▤'), h('span', null, 'Librarry')),
    nav,
    foot,
  );
  viewEl = h('main', { class: 'view', id: 'view' });
  mount(app, h('div', { class: 'shell' }, sidebar, viewEl));
}

function updateNav(path: string): void {
  for (const { el, path: p } of navLinks) {
    const active = p === '/' ? path === '/' : path === p || path.startsWith(p + '/');
    el.classList.toggle('active', active);
  }
}

async function renderRoute(): Promise<void> {
  if (!viewEl) return;
  const seq = ++routeSeq;
  const { path, query } = parseHash(window.location.hash);
  // Role=user lands on the request portal; admins keep the dashboard default.
  if (path === '/' && !isAdmin()) {
    const target = '#/requests';
    if (window.location.hash !== target) {
      window.history.replaceState(null, '', window.location.pathname + window.location.search + target);
    }
    await renderRoute();
    return;
  }
  updateNav(path);
  const match = matchRoute(routes, path);
  if (!match) {
    viewEl.replaceChildren(
      h(
        'div',
        { class: 'view-body' },
        h('div', { class: 'card' }, h('h2', null, 'Page not found'), h('p', { class: 'muted' }, `No route for ${path}.`), h('a', { href: '#/' }, '← Dashboard')),
      ),
    );
    return;
  }
  const ctx: RouteContext = { path, segments: match.segments, params: match.params, query };
  try {
    const el = await match.def.handler(ctx);
    if (seq !== routeSeq || !viewEl) return;
    viewEl.replaceChildren(el);
    window.scrollTo(0, 0);
  } catch (err) {
    if (seq !== routeSeq || !viewEl) return;
    viewEl.replaceChildren(errorBox(err, () => { void renderRoute(); }));
  }
}

async function boot(): Promise<void> {
  mount(app, h('div', { class: 'boot' }, loadingBox('Connecting to Librarry…')));
  const me = await loadMe();
  if (!me) {
    showLogin();
    return;
  }
  buildShell();
  if (!booted) {
    booted = true;
    window.addEventListener('hashchange', () => { void renderRoute(); });
  }
  await renderRoute();
}

window.addEventListener('librarry:unauthorized', () => {
  if (currentMe) {
    setCurrentMe(null);
    toast('Not authorized — please sign in again.', 'error');
    showLogin();
  }
});

let started = false;
function start(): void {
  if (started) return;
  started = true;
  void boot();
}
window.addEventListener('DOMContentLoaded', start);
if (document.readyState !== 'loading') start();
