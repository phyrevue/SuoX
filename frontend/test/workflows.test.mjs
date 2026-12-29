import assert from 'node:assert/strict';
import test from 'node:test';
import { createLatestRequests } from '../src/utils/latestRequest.ts';
import { selectableSyncEntries, selectedSyncEntries } from '../src/utils/syncSelection.ts';
import { buildBreadcrumbs, collapseBreadcrumbs } from '../src/utils/breadcrumbs.ts';
import { DEFAULT_COLUMN_CONFIG, resizeColumnPair } from '../src/utils/columns.ts';
import { getStoredPref, setStoredPref } from '../src/utils/storage.ts';
import { moveTabBetweenPanes } from '../src/utils/tabOrder.ts';
import { classifyFileIcon } from '../src/utils/fileIcon.ts';
import { hasFileExtension } from '../src/utils/format.ts';
import {
  LOCALE_OPTIONS,
  detectLocale,
  getLoadedDictionary,
  loadAllDictionaries,
  loadDictionary,
  isLocale,
  localeToHtmlLang,
} from '../src/i18n/dictionaries.ts';
import {
  LIVE_VIEW_MIN_HEIGHT,
  LIVE_VIEW_MIN_WIDTH,
  defaultFloatingRect,
  moveFloatingRect,
  resizeFloatingRect,
} from '../src/utils/floatingWindow.ts';
import { applyLiveViewChunk } from '../src/utils/liveViewText.ts';
import {
  extractFrontmatter,
  flushPendingSnapshot,
  isContainedRelativeAssetPath,
  isMarkdownFileName,
  isRelativeAssetUrl,
  receiveLiveSnapshot,
  resolveRelativeDocumentPath,
  sanitizeMarkdownUrl,
} from '../src/utils/liveViewMarkdown.ts';
import {
  WorkspaceCommandDeduper,
  WorkspaceSnapshotPusher,
  applyWorkspaceCommand,
  buildWorkspaceSnapshot,
  redactAuditSummary,
} from '../src/state/workspaceStore.ts';
import {
  applyArchiveExtension,
  defaultArchiveBaseName,
  parseArchiveName,
} from '../src/utils/archive.ts';
import {
  isTaskRunning,
  pruneTransferSpeeds,
  sumActiveTransferSpeed,
} from '../src/utils/transferStats.ts';

test('late directory success or error cannot displace newer navigation', async () => {
  const requests = createLatestRequests();
  const { promise: oldListing, resolve: resolveOld } = Promise.withResolvers();
  const { promise: oldError, reject: rejectOld } = Promise.withResolvers();
  const applied = [];
  const go = async (key, response) => {
    const isLatest = requests.start(key);
    try {
      const listing = await response;
      if (isLatest()) applied.push(listing);
    } catch (error) {
      if (isLatest()) applied.push(error.message);
    }
  };
  const first = go('left', oldListing);
  const second = go('left', oldError);
  await go('right', Promise.resolve('right contents'));
  await go('left', Promise.resolve('latest left contents'));
  resolveOld('stale directory');
  rejectOld(new Error('stale error'));
  await Promise.all([first, second]);
  assert.deepEqual(applied, ['right contents', 'latest left contents']);

  const { promise: orphan, resolve: finishClosedTab } = Promise.withResolvers();
  const closedTab = go('closed', orphan);
  requests.invalidate('closed');
  finishClosedTab('closed tab');
  await closedTab;
  assert.equal(applied.length, 2);
});

test('sync submits only checked files allowed by the chosen direction', () => {
  const entries = [
    { relPath: 'left.txt', status: 'left_only' },
    { relPath: 'right.txt', status: 'right_newer' },
    { relPath: 'conflict.txt', status: 'different' },
    { relPath: 'same.txt', status: 'same' },
    { relPath: 'folder', status: 'left_only', isDir: true },
  ];
  assert.deepEqual(selectableSyncEntries(entries, 'left_to_right').map((entry) => entry.relPath), ['left.txt', 'conflict.txt']);
  assert.deepEqual(selectedSyncEntries(entries, 'left_to_right', new Set(['conflict.txt', 'right.txt', 'same.txt'])), [entries[2]]);
  assert.deepEqual(selectedSyncEntries(entries, 'bidirectional', new Set(['right.txt', 'conflict.txt', 'folder'])), [entries[1]]);
  assert.deepEqual(selectedSyncEntries(entries, 'right_to_left', new Set()), []);
});

test('long breadcrumbs collapse middle segments while keeping root and current folder', () => {
  const crumbs = buildBreadcrumbs('/data/home/researcher/run/project/workspace');
  const wide = collapseBreadcrumbs(crumbs, 640);
  assert.equal(wide.collapsed.length, 0);
  assert.equal(wide.leading.length, crumbs.length);

  const narrow = collapseBreadcrumbs(crumbs, 220);
  assert.equal(narrow.leading.length, 1);
  assert.equal(narrow.leading[0].fullPath, '/');
  assert.ok(narrow.collapsed.length > 0);
  assert.equal(narrow.trailing[narrow.trailing.length - 1].label, 'workspace');
});

test('column resizing preserves adjacent sum and respects min/max bounds', () => {
  const start = { ...DEFAULT_COLUMN_CONFIG.widths };
  const resizedMid = resizeColumnPair(start, 'size', 'perms', 20, 260);
  assert.equal(resizedMid.size, start.size + 20);
  assert.equal(resizedMid.perms, start.perms - 20);

  const resizedFromName = resizeColumnPair(start, null, 'size', -30, 260);
  assert.equal(resizedFromName.size, start.size + 30);
  assert.equal(resizedFromName.perms, start.perms);

  const clamped = resizeColumnPair(start, null, 'size', -500, 140);
  assert.equal(clamped.size, start.size + 20);
});

test('file icon classifier distinguishes common formats and special files', () => {
  assert.equal(classifyFileIcon({ name: 'config.predict.toml', isDir: false }).kind, 'config');
  assert.equal(classifyFileIcon({ name: 'transfer.example.json', isDir: false }).kind, 'json');
  assert.equal(classifyFileIcon({ name: 'gpu_status_all.sh', isDir: false }).kind, 'shell');
  assert.equal(classifyFileIcon({ name: 'model.safetensors', isDir: false }).kind, 'model');
  assert.equal(classifyFileIcon({ name: 'README.md', isDir: false }).kind, 'markdown');
  assert.equal(classifyFileIcon({ name: 'archive.tar.gz', isDir: false }).kind, 'archive');
  assert.equal(classifyFileIcon({ name: '.git', isDir: true }).kind, 'folder-git');
  assert.equal(classifyFileIcon({ name: 'run_bin', isDir: false, mode: 0o755 }).kind, 'executable');
});

test('hasFileExtension detects extensionless files and dotfiles accurately', () => {
  assert.equal(hasFileExtension('config.toml'), true);
  assert.equal(hasFileExtension('job.err'), true);
  assert.equal(hasFileExtension('archive.tar.gz'), true);
  assert.equal(hasFileExtension('.env.local'), true);
  assert.equal(hasFileExtension('Makefile'), false);
  assert.equal(hasFileExtension('README'), false);
  assert.equal(hasFileExtension('output_data'), false);
  assert.equal(hasFileExtension('.bashrc'), false);
  assert.equal(hasFileExtension('trailing.'), false);
});

test('i18n dictionaries cover all locales with matching keys and placeholders', async () => {
  const expectedLocales = ['zh', 'zh-TW', 'en', 'ja', 'ko', 'fr', 'de', 'es', 'pt', 'ru', 'it', 'vi'];
  assert.deepEqual(
    LOCALE_OPTIONS.map((opt) => opt.code),
    expectedLocales,
  );
  const dictionaries = await loadAllDictionaries();
  assert.equal(dictionaries.zh.appName, '双梭');
  assert.equal(dictionaries['zh-TW'].appName, '雙梭');
  const baseKeys = Object.keys(dictionaries.zh);
  assert.ok(baseKeys.length > 200);
  const extractPlaceholders = (text) => [...new Set(text.match(/\{[a-zA-Z0-9_]+\}/g) || [])].sort();

  for (const locale of expectedLocales) {
    assert.equal(isLocale(locale), true);
    assert.ok(localeToHtmlLang(locale).length > 0);
    const dict = dictionaries[locale];
    assert.deepEqual(Object.keys(dict).sort(), [...baseKeys].sort(), `key mismatch in ${locale}`);
    for (const key of baseKeys) {
      assert.ok(typeof dict[key] === 'string' && dict[key].trim().length > 0, `empty ${locale}.${key}`);
      assert.deepEqual(
        extractPlaceholders(dict[key]),
        extractPlaceholders(dictionaries.zh[key]),
        `placeholder mismatch in ${locale}.${key}`,
      );
    }
  }
});

test('locale dictionaries load once and are cached', async () => {
  assert.ok(getLoadedDictionary('en'), 'English fallback is always loaded');
  const first = loadDictionary('ja');
  const second = loadDictionary('ja');
  const [a, b] = await Promise.all([first, second]);
  assert.equal(a, b);
  assert.equal(getLoadedDictionary('ja'), a);
  assert.equal(a.appName.length > 0, true);
});

test('detectLocale maps browser languages to supported SuoX locales', () => {
  assert.equal(detectLocale('zh-CN'), 'zh');
  assert.equal(detectLocale('zh-Hans-CN'), 'zh');
  assert.equal(detectLocale('zh-TW'), 'zh-TW');
  assert.equal(detectLocale('zh-HK'), 'zh-TW');
  assert.equal(detectLocale('zh-Hant'), 'zh-TW');
  assert.equal(detectLocale('ja-JP'), 'ja');
  assert.equal(detectLocale('ko-KR'), 'ko');
  assert.equal(detectLocale('fr-FR'), 'fr');
  assert.equal(detectLocale('de-DE'), 'de');
  assert.equal(detectLocale('es-ES'), 'es');
  assert.equal(detectLocale('es-MX'), 'es');
  assert.equal(detectLocale('pt-BR'), 'pt');
  assert.equal(detectLocale('ru-RU'), 'ru');
  assert.equal(detectLocale('it-IT'), 'it');
  assert.equal(detectLocale('vi-VN'), 'vi');
  assert.equal(detectLocale('en-US'), 'en');
  assert.equal(detectLocale('nl-NL'), 'en');
  assert.equal(isLocale('nl'), false);
});

test('floating window move and resize stay clamped within viewport and minimum bounds', () => {
  const start = defaultFloatingRect(1360, 860);
  assert.equal(start.w, 840);
  assert.equal(start.h, 560);

  const moved = moveFloatingRect(start, -2000, -500, 1360, 860);
  assert.equal(moved.y, 0);
  assert.ok(moved.x + moved.w >= 120);

  const shrunkSE = resizeFloatingRect(start, 'se', -900, -900, 1360, 860);
  assert.equal(shrunkSE.w, LIVE_VIEW_MIN_WIDTH);
  assert.equal(shrunkSE.h, LIVE_VIEW_MIN_HEIGHT);

  const grewNW = resizeFloatingRect(start, 'nw', -100, -80, 1360, 860);
  assert.equal(grewNW.x + grewNW.w, start.x + start.w);
  assert.equal(grewNW.y + grewNW.h, start.y + start.h);
  assert.equal(grewNW.w, start.w + 100);
  assert.equal(grewNW.h, start.h + 80);
});

test('live view normalizes standalone CR and split CRLF chunks like local editors', () => {
  let state = { text: '', pendingCR: false, truncated: false };

  // Bare CR (e.g. tqdm progress bars) breaks into separate lines.
  state = applyLiveViewChunk(state, '0%| | 0/151\r1%| | 1/151\r2%| | 2/151', true, false, 1024);
  assert.equal(state.text, '0%| | 0/151\n1%| | 1/151\n2%| | 2/151');
  assert.equal(state.pendingCR, false);

  // Split CRLF across consecutive polls does not create a double newline.
  state = applyLiveViewChunk(state, '\r\nlineA\r', false, false, 1024);
  assert.equal(state.pendingCR, true);
  state = applyLiveViewChunk(state, '\nlineB\r\n', false, false, 1024);
  assert.equal(state.pendingCR, false);
  assert.equal(state.text, '0%| | 0/151\n1%| | 1/151\n2%| | 2/151\nlineA\nlineB\n');

  // Truncation cuts cleanly on normalized line boundaries.
  const trimmed = applyLiveViewChunk(state, 'lineC\rlineD', false, false, 16);
  assert.equal(trimmed.truncated, true);
  assert.equal(trimmed.text, 'lineC\nlineD');
});

test('getStoredPref and setStoredPref migrate legacy tuu-sftp-* keys to suox-*', () => {
  const map = new Map([['tuu-sftp-theme', 'nord']]);
  const storage = {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => { map.set(k, v); },
    removeItem: (k) => { map.delete(k); },
  };
  assert.equal(getStoredPref('theme', storage), 'nord');
  assert.equal(map.get('suox-theme'), 'nord');
  assert.equal(map.has('tuu-sftp-theme'), false);

  map.set('tuu-sftp-font-size', '15');
  setStoredPref('font-size', '14', storage);
  assert.equal(map.get('suox-font-size'), '14');
  assert.equal(map.has('tuu-sftp-font-size'), false);
});

test('moveTabBetweenPanes reorders within a pane and moves tabs across panes safely', () => {
  const mk = (id) => ({ id });
  let fallbackCounter = 0;
  const makeFallback = () => ({ id: `fb-${++fallbackCounter}` });

  // 1. Reorder within left pane (move a after c => [b, c, a]).
  const s1 = moveTabBetweenPanes(
    { leftTabs: [mk('a'), mk('b'), mk('c')], rightTabs: [mk('r1')], leftActiveId: 'a', rightActiveId: 'r1' },
    'left',
    'a',
    'left',
    3,
    makeFallback,
  );
  assert.equal(s1.changed, true);
  assert.deepEqual(s1.leftTabs.map((t) => t.id), ['b', 'c', 'a']);
  assert.equal(s1.leftActiveId, 'a');

  // 2. Same-slot drop is a no-op.
  const noop = moveTabBetweenPanes(s1, 'left', 'b', 'left', 1, makeFallback);
  assert.equal(noop.changed, false);

  // 3. Move active tab from left to right at index 0.
  const s2 = moveTabBetweenPanes(s1, 'left', 'a', 'right', 0, makeFallback);
  assert.equal(s2.changed, true);
  assert.deepEqual(s2.leftTabs.map((t) => t.id), ['b', 'c']);
  assert.equal(s2.leftActiveId, 'c');
  assert.deepEqual(s2.rightTabs.map((t) => t.id), ['a', 'r1']);
  assert.equal(s2.rightActiveId, 'a');
  assert.equal(s2.spawnedFallback, undefined);

  // 4. Moving the sole remaining tab from right to left spawns a fallback tab in right.
  const s3 = moveTabBetweenPanes(
    { leftTabs: [mk('l1')], rightTabs: [mk('only-r')], leftActiveId: 'l1', rightActiveId: 'only-r' },
    'right',
    'only-r',
    'left',
    1,
    makeFallback,
  );
  assert.equal(s3.changed, true);
  assert.deepEqual(s3.leftTabs.map((t) => t.id), ['l1', 'only-r']);
  assert.equal(s3.leftActiveId, 'only-r');
  assert.deepEqual(s3.rightTabs.map((t) => t.id), ['fb-1']);
  assert.equal(s3.rightActiveId, 'fb-1');
  assert.equal(s3.spawnedFallback?.side, 'right');
  assert.equal(s3.spawnedFallback?.tab.id, 'fb-1');
});

test('archive filename parsing, default naming, and format extension switching', () => {
  assert.deepEqual(parseArchiveName('bgw-workflow.tar.gz'), {
    format: 'tar.gz',
    ext: '.tar.gz',
    stem: 'bgw-workflow',
  });
  assert.deepEqual(parseArchiveName('OUTPUT.LOG.GZ'), {
    format: 'gz',
    ext: '.gz',
    stem: 'OUTPUT.LOG',
  });
  assert.deepEqual(parseArchiveName('backup.7z'), {
    format: '7z',
    ext: '.7z',
    stem: 'backup',
  });
  assert.equal(parseArchiveName('.tar.gz'), null);
  assert.equal(parseArchiveName('README.md'), null);

  assert.equal(defaultArchiveBaseName([{ name: 'Si64', isDir: true }]), 'Si64');
  assert.equal(defaultArchiveBaseName([{ name: 'report.pdf', isDir: false }]), 'report');
  assert.equal(defaultArchiveBaseName([{ name: 'bgw-workflow.tar.gz', isDir: false }]), 'bgw-workflow');
  assert.equal(
    defaultArchiveBaseName(
      [
        { name: 'Si8', isDir: true },
        { name: 'Si64', isDir: true },
      ],
      'PDEP-berkeleyGW',
    ),
    'PDEP-berkeleyGW',
  );
  assert.equal(defaultArchiveBaseName([{ name: 'a' }, { name: 'b' }], '/'), 'archive');

  assert.equal(applyArchiveExtension('Si64', 'tar.gz'), 'Si64.tar.gz');
  assert.equal(applyArchiveExtension('Si64.tar.gz', 'zip'), 'Si64.zip');
  assert.equal(applyArchiveExtension('Si64.zip', 'tar.zst'), 'Si64.tar.zst');
  assert.equal(applyArchiveExtension('   ', 'tar'), '');
});

test('transfer speed aggregation sums only actively running tasks and prunes stale entries', () => {
  const tasks = [
    { id: 't1', state: 'transferring', running: true },
    { id: 't2', state: 'transferring', running: true },
    { id: 't3', state: 'pending', running: true },
    { id: 't4', state: 'paused', running: false },
    { id: 't5', state: 'done', running: false },
    { id: 't6', state: 'transferring', running: false },
    { id: 't7', state: 'done', running: true },
  ];
  const speeds = {
    t1: 4_100_000,
    t2: 2_900_000,
    t3: 0,
    t4: 5_000_000,
    t5: 3_000_000,
    t6: 1_500_000,
    t7: 2_000_000,
    orphan: 9_000_000,
  };

  assert.equal(isTaskRunning(tasks[0]), true);
  assert.equal(isTaskRunning(tasks[3]), false);
  assert.equal(isTaskRunning(tasks[5]), false);
  assert.equal(isTaskRunning(tasks[6]), false);
  assert.equal(sumActiveTransferSpeed(tasks, speeds), 7_000_000);

  const pruned = pruneTransferSpeeds(tasks, speeds);
  assert.deepEqual(pruned, { t1: 4_100_000, t2: 2_900_000 });
  assert.equal(pruneTransferSpeeds(tasks, pruned), pruned);
});

test('markdown live view sanitizes URLs, parses frontmatter, and protects active selections', () => {
  assert.equal(isMarkdownFileName('README.md'), true);
  assert.equal(isMarkdownFileName('report.MARKDOWN'), true);
  assert.equal(isMarkdownFileName('train.log'), false);

  // URL sanitization blocks XSS/exfiltration schemes while allowing safe targets.
  assert.equal(sanitizeMarkdownUrl('https://example.com/docs'), 'https://example.com/docs');
  assert.equal(sanitizeMarkdownUrl('#section-1'), '#section-1');
  assert.equal(sanitizeMarkdownUrl('./plots/loss.png'), './plots/loss.png');
  assert.equal(sanitizeMarkdownUrl('javascript:alert(1)'), '');
  assert.equal(sanitizeMarkdownUrl('JaVaScRiPt:alert(1)'), '');
  assert.equal(sanitizeMarkdownUrl('java%09script:alert(1)'), '');
  assert.equal(sanitizeMarkdownUrl('data:text/html,<script>alert(1)</script>'), '');
  assert.equal(sanitizeMarkdownUrl('vbscript:msgbox(1)'), '');
  assert.equal(sanitizeMarkdownUrl('//evil.example/a.png'), '');

  // Relative document link resolution.
  assert.equal(resolveRelativeDocumentPath('/data/exp/run_1/report.md', './notes.md'), '/data/exp/run_1/notes.md');
  assert.equal(resolveRelativeDocumentPath('/data/exp/run_1/report.md', '../summary.md#top'), '/data/exp/summary.md');
  assert.equal(resolveRelativeDocumentPath('/data/exp/run_1/report.md', 'https://example.com'), null);

  // Relative asset containment blocks parent directory traversal (P1 #13 defense-in-depth).
  assert.equal(isContainedRelativeAssetPath('./plots/loss.png'), true);
  assert.equal(isContainedRelativeAssetPath('sub/../plots/loss.png'), true);
  assert.equal(isContainedRelativeAssetPath('../outside.png'), false);
  assert.equal(isContainedRelativeAssetPath('plots/../../outside.png'), false);
  assert.equal(isContainedRelativeAssetPath('%2e%2e/outside.png'), false);
  assert.equal(isContainedRelativeAssetPath('/etc/passwd'), false);
  assert.equal(isRelativeAssetUrl('../../outside.png'), false);
  assert.equal(isRelativeAssetUrl('./plots/fig.png'), true);

  // Frontmatter extraction.
  const fm = extractFrontmatter('---\ntitle: "Run 042"\nauthor: SuoX\n---\n\n# Heading\nBody');
  assert.deepEqual(fm.entries, [
    { key: 'title', value: 'Run 042' },
    { key: 'author', value: 'SuoX' },
  ]);
  assert.equal(fm.body, '# Heading\nBody');

  // Selection-preserving refresh holds updates while user selects text.
  let state = { displayed: 'v1', pending: null, pendingCount: 0 };
  state = receiveLiveSnapshot(state, 'v2', true);
  state = receiveLiveSnapshot(state, 'v3', true);
  assert.equal(state.displayed, 'v1');
  assert.equal(state.pending, 'v3');
  assert.equal(state.pendingCount, 2);

  const flushed = flushPendingSnapshot(state);
  assert.equal(flushed.displayed, 'v3');
  assert.equal(flushed.pending, null);
  assert.equal(flushed.pendingCount, 0);
});

test('workspace store builds snapshots and deduplicates repeated command IDs', () => {
  const snap = buildWorkspaceSnapshot({
    revision: 7,
    activeSide: 'left',
    leftActiveId: 'l1',
    rightActiveId: 'r1',
    leftTabs: [
      {
        id: 'l1',
        title: 'Local',
        endpointId: 'local',
        path: '/tmp',
        history: ['/tmp'],
        historyIndex: 0,
        entries: [],
        loading: false,
        showHidden: false,
        filter: '',
        sortBy: 'name',
        sortAsc: true,
        selectedPaths: ['/tmp/a.md'],
        focusedIndex: 0,
      },
    ],
    rightTabs: [],
    liveView: null,
  });
  assert.equal(snap.revision, 7);
  assert.equal(snap.leftTabs[0].selectedPaths[0], '/tmp/a.md');
  assert.equal(snap.liveView, undefined);

  const deduper = new WorkspaceCommandDeduper();
  assert.equal(deduper.has('cmd-1'), false);
  const firstAck = { commandId: 'cmd-1', ok: true, revision: 7, snapshot: snap };
  deduper.record('cmd-1', firstAck);
  assert.equal(deduper.has('cmd-1'), true);
  assert.deepEqual(deduper.get('cmd-1'), firstAck);
});

test('workspace command reducer preserves rapid sequential mutations before render and handles retries', () => {
  let tabSeq = 1;
  const mkTab = (path, id) => ({
    id: id ?? `t-${++tabSeq}`,
    title: 'Local',
    endpointId: 'local',
    path,
    history: [path],
    historyIndex: 0,
    entries: [],
    loading: false,
    showHidden: false,
    filter: '',
    sortBy: 'name',
    sortAsc: true,
    selectedPaths: [],
    focusedIndex: -1,
  });

  let state = {
    revision: 1,
    activeSide: 'left',
    leftActiveId: 'l1',
    rightActiveId: 'r1',
    leftTabs: [mkTab('/work', 'l1')],
    rightTabs: [mkTab('/work', 'r1')],
    liveView: null,
  };
  const helpers = {
    sites: [],
    homeDir: '/work',
    localTitle: 'Local',
    makeLocalTab: (p) => mkTab(p),
  };
  const deduper = new WorkspaceCommandDeduper();

  // Back-to-back open_tab #1 and open_tab #2 without any React commit between them.
  const r1 = applyWorkspaceCommand(state, { commandId: 'c1', action: 'open_tab', side: 'left', path: '/a' }, helpers);
  assert.equal(r1.ack.ok, true);
  state = r1.nextState;
  deduper.record('c1', r1.ack);

  const r2 = applyWorkspaceCommand(state, { commandId: 'c2', action: 'open_tab', side: 'left', path: '/b' }, helpers);
  assert.equal(r2.ack.ok, true);
  state = r2.nextState;
  deduper.record('c2', r2.ack);

  // Both tabs exist on left pane (initial l1 + /a + /b = 3 tabs).
  assert.equal(state.leftTabs.length, 3);
  assert.deepEqual(state.leftTabs.map((t) => t.path), ['/work', '/a', '/b']);

  // Immediate navigate_pane + select_paths on the newly created active tab.
  const r3 = applyWorkspaceCommand(
    state,
    { commandId: 'c3', action: 'navigate_pane', side: 'left', path: '/b/sub' },
    helpers,
  );
  assert.equal(r3.ack.ok, true);
  state = r3.nextState;

  const r4 = applyWorkspaceCommand(
    state,
    { commandId: 'c4', action: 'select_paths', side: 'left', paths: ['/b/sub/report.md'] },
    helpers,
  );
  assert.equal(r4.ack.ok, true);
  state = r4.nextState;
  assert.equal(state.leftTabs[2].path, '/b/sub');
  assert.deepEqual(state.leftTabs[2].selectedPaths, ['/b/sub/report.md']);

  // Stale baseRevision fails with conflict without mutating state.
  const stale = applyWorkspaceCommand(
    state,
    { commandId: 'c5', action: 'focus_pane', side: 'right', baseRevision: 2 },
    helpers,
  );
  assert.equal(stale.ack.ok, false);
  assert.equal(stale.ack.errorCode, 'conflict');
  assert.equal(stale.nextState, state);

  // Deduper returns original recorded ACK for duplicate c1 delivery.
  assert.equal(deduper.get('c1')?.revision, r1.ack.revision);
  assert.equal(deduper.get('c1')?.snapshot?.leftTabs.length, 2);
});

test('workspace snapshot pusher serializes delayed updates monotonically and audit redaction scrubs tokens', async () => {
  const delivered = [];
  const resolvers = [];
  const pusher = new WorkspaceSnapshotPusher((snap) => {
    delivered.push(snap.revision);
    return new Promise((resolve) => {
      resolvers.push(resolve);
    });
  });

  const mkSnap = (rev) => ({
    revision: rev,
    activeSide: 'left',
    leftActiveId: 'l1',
    rightActiveId: 'r1',
    leftTabs: [],
    rightTabs: [],
  });

  pusher.enqueue(mkSnap(10));
  pusher.enqueue(mkSnap(11)); // queued while 10 in flight
  pusher.enqueue(mkSnap(12)); // coalesces 11 while 10 in flight
  pusher.enqueue(mkSnap(9));  // stale revision discarded

  assert.deepEqual(delivered, [10]);
  resolvers.shift()();
  await Promise.resolve();
  await Promise.resolve();
  assert.deepEqual(delivered, [10, 12]);
  resolvers.shift()();
  await pusher.flushIdle();
  assert.deepEqual(delivered, [10, 12]);

  assert.equal(
    redactAuditSummary('/tmp/run?token=supersecretvalue123&mode=1', 120),
    '/tmp/run?token=[REDACTED]&mode=1',
  );
  assert.equal(redactAuditSummary('a'.repeat(20), 10).length, 10);
});
