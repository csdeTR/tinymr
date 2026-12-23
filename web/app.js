(function () {
  'use strict';

  var tr = window.t;
  var STORE_KEY = 'tinymr-proto-v1';
  var SPEED = 1;
  var IDLE_MS = 15000;
  var APP_VERSION = '1.0.3';
  var DEFAULT_BRAND = 'Tiny MusicRadio';
  var DEFAULT_LANG = 'zh-CN';
  var DEFAULT_FONT_URL = 'https://dist.csdetr.dpdns.org/MiSansVF.ttf';
  var DEFAULT_FONT_FAMILY = 'MiSans VF';
  var SYSTEM_FONT_STACK = 'ui-sans-serif, -apple-system, "Segoe UI", "Noto Sans SC", "PingFang SC", "Microsoft YaHei", sans-serif';
  var REPO_URL = 'https://github.com/csdeTR/tinymr';
  var PLAYER_MODE_KEY = 'tmr.player.mode';
  var TAB_ID = (function () {
    try {
      if (window.crypto && crypto.randomUUID) return crypto.randomUUID();
    } catch (e) {}
    return 'tab-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 12);
  })();
  function storedPlayerMode() {
    try {
      var value = localStorage.getItem(PLAYER_MODE_KEY);
      return value === 'cache' ? 'cache' : 'live';
    } catch (e) { return 'live'; }
  }

  var unlockAfterAuth = null;
  var player = {
    playing: false, hls: null, mode: storedPlayerMode(), unlocked: false, loading: false,
    lastTrackId: '', offlineNotified: false, wantPlay: false, conn: 'ok',
    offlineSince: 0, lastProgressAt: 0, lastTime: 0, stalledSince: 0,
    reconnectBusy: false, nextProbeAt: 0, probeFailures: 0, pingFailures: 0, rebuildAt: 0, lastFragSN: 0,
    lastStreamStatus: 0, retryTimer: null, retryCount: 0, cacheSession: false,
    volumePercent: 100, volumeWarned: false, volumeBlocked: false,
    audioCtx: null, audioGain: null, audioSource: null, audioSourceEl: null,
    startSeq: 0, eventSource: null, controlBootId: '', stopSeq: 0
  };
  var audioEl = null;
  var UPLOAD_WARN_FILES = 100;
  var UPLOAD_WARN_BYTES = 325 * 1024 * 1024;

  var LOCAL_CACHE_KEY = 'tmr.localCache';
  var LOCAL_CACHE_VERSION = 2;
  var LIB_WIDTH_KEY = 'tmr.library.widths';
  var libColWidths = { bitrate: 96, duration: 88, storage: 120, addedAt: 110 };
  try {
    var savedWidths = JSON.parse(localStorage.getItem(LIB_WIDTH_KEY) || '{}');
    ['bitrate', 'duration', 'storage', 'addedAt'].forEach(function (key) {
      var value = Number(savedWidths[key]);
      if (value >= 60 && value <= 320) libColWidths[key] = value;
    });
  } catch (e) { /* 忽略 */ }
  var PLAY_TABS_KEY = 'tmr.playTabs';
  var PLAY_OWNER_KEY = 'tmr.playOwner';
  var PLAY_KICK_KEY = 'tmr.playKick';
  var PLAY_LOCK_NAME = 'tinymr-playback-lock';
  var PLAY_CHANNEL_NAME = 'tinymr-playback';
  var PLAY_OWNER_TTL = 15000;
  var CACHE_CLEAR_PENDING = 'tmr.cache.clearPending';
  var CACHE_CLEAR_TOKEN = 'tmr.cache.clearToken';
  var CACHE_DB_NAME = 'tmr-cache';
  var CACHE_DB_VERSION = 1;
  var CACHE_MAX_BYTES = 256 * 1024 * 1024;
  var CACHE_TAB_TTL = 90 * 1000;
  var localCache = {
    enabled: true, memorySeconds: 60, supported: true, dbPromise: null,
    gen: 0, active: false, prefetch: null, state: null, stats: { bytes: 0, stored: 0, total: 0, degraded: false },
    clearToken: 0
  };
  var playTabs = { timer: null, registered: false, restore: false };
  var playOwner = { held: false, release: null, channel: null, heartbeat: null, lastNonce: '', queryWaiters: {} };
  var cacheClear = { timer: null, deadline: 0 };
  var cachePruneAt = 0;
  var cacheWindowPruneAt = 0;
  var cacheStatsAt = 0;


  async function api(path, options) {
    options = options || {};
    var timeoutMs = Number(options.timeoutMs) || 0;
    delete options.timeoutMs;
    var headers = options.headers || {};
    if (options.body && typeof options.body !== 'string' && !(options.body instanceof FormData)) {
      headers['Content-Type'] = 'application/json';
      options.body = JSON.stringify(options.body);
    }
    if ((options.method || 'GET') !== 'GET') headers['X-TMR-CSRF'] = '1';
    options.headers = headers;
    options.credentials = 'same-origin';
    var timer = null;
    var controller = null;
    if (timeoutMs && window.AbortController) {
      controller = new AbortController();
      options.signal = controller.signal;
      timer = setTimeout(function () { controller.abort(); }, timeoutMs);
    }
    var res;
    try {
      res = await fetch(path, options);
    } catch (e) {
      if (controller && controller.signal.aborted) {
        var timeoutErr = new Error(tr('settings.m204'));
        timeoutErr.code = 'timeout';
        throw timeoutErr;
      }
      throw e;
    } finally {
      if (timer) clearTimeout(timer);
    }
    var data = null;
    try { data = await res.json(); } catch (e) { /* 空响应 */ }
    if (!res.ok) {
      var code = data && data.error ? data.error.code : '';
      var err = new Error(apiErrorMessage(data, tr('play.m052')));
      err.status = res.status;
      err.code = code;
      err.detail = data && data.error ? (data.error.detail || '') : '';
      throw err;
    }
    return data;
  }

  function apiErrorMessage(data, fallback) {
    var code = data && data.error ? data.error.code : '';
    var msg = data && data.error ? data.error.message : fallback;
    if (code && window.TMR_I18N) {
      var pack = window.TMR_I18N.packs[window.TMR_I18N.currentLang()] || {};
      if (pack['err.' + code]) msg = pack['err.' + code];
    }
    return msg;
  }

  function adaptSettings(pub) {
    if (!pub) return;
    state.brand = pub.brand || DEFAULT_BRAND;
    var s = pub;
    s.aboutMarkdown = pub.pageInfo || '';
    if (typeof s.cacheExtended !== 'boolean') s.cacheExtended = false;
    if (typeof s.shuffleResetOnQueueChange !== 'boolean') s.shuffleResetOnQueueChange = true;
    s.shuffleAfter = Math.max(0, Math.min(9999, Number(s.shuffleAfter) || 0));
    if (!s.libraryColumns || (s.libraryColumns.version !== 1 && s.libraryColumns.version !== 2 && s.libraryColumns.version !== 3)) {
      s.libraryColumns = { version: 3, artist: true, album: true, bitrate: true, duration: true, addedAt: false, storage: false };
    } else {
      if (s.libraryColumns.version === 1) {
        s.libraryColumns.version = 2;
        s.libraryColumns.storage = false;
      }
      if (s.libraryColumns.version === 2) {
        s.libraryColumns.version = 3;
        s.libraryColumns.addedAt = false;
      }
    }
    if (!s.originalsColumns || s.originalsColumns.version !== 1) {
      s.originalsColumns = { version: 1, fileName: true, artist: true, album: true, size: true, directory: false, addedAt: true };
    }
    if (!s.storages || !s.storages.length) {
      s.storages = [{ id: 'local', name: '', type: 'local', builtin: true, endpoint: '', bucket: '', region: '', accessKey: '', secretKey: '', url: '', username: '', password: '', secretSet: false }];
    }
    if (!s.dock) s.dock = { alwaysActive: false, active: { bgAlpha: 0.72, alpha: 1, scale: 1 }, hidden: { bgAlpha: 0.34, alpha: 0.55, scale: 0.88, offsetY: 12 } };
    if (!s.appearance) s.appearance = { mode: 'dark', font: { source: 'url', url: DEFAULT_FONT_URL, family: DEFAULT_FONT_FAMILY }, artwork: '', dark: { accent: '#ffb46b', playBg: '', adminBg: '' }, light: { accent: '#b25a1f', playBg: '', adminBg: '' } };
    if (!s.appearance.artwork) s.appearance.artwork = '';
    if (!s.appearance.favicon) s.appearance.favicon = { icon64: '', icon128: '', icon300: '' };
    if (!s.lowMemory) s.lowMemory = {};
    ['sequentialImport', 'weakPasswordHash', 'limitGoMemory', 'ffmpegSingleThread', 'serialUploads', 'compactSqlite'].forEach(function (key) {
      if (typeof s.lowMemory[key] !== 'boolean') s.lowMemory[key] = false;
    });
    if (!s.timezone) s.timezone = 'UTC';
    state.settings = s;
  }

  function adaptCurrent(cur) {
    if (!cur || !cur.trackId) return { playing: false, startedAt: 0, trackId: null, title: '', artist: '', album: '', offsetSec: 0, durationMs: 0 };
    return {
      playing: !!cur.playing, startedAt: cur.playing ? Date.now() : 0, trackId: cur.trackId,
      title: cur.title || '', artist: cur.artist || '', album: cur.album || '',
      offsetSec: (Number(cur.positionMs) || 0) / 1000, durationMs: Number(cur.durationMs) || 0
    };
  }

  function ensureAudio() {
    if (audioEl) return;
    audioEl = document.createElement('audio');
    audioEl.preload = 'none';
    audioEl.setAttribute('playsinline', '');
    audioEl.id = 'tmr-audio';
    audioEl.addEventListener('error', function () {
      var code = audioEl && audioEl.error ? audioEl.error.code : 0;
      console.error('[tmr] audio element error', code);
    });
    audioEl.addEventListener('play', updateMediaSession);
    audioEl.addEventListener('pause', updateMediaSession);
    audioEl.addEventListener('playing', function () {
      player.lastProgressAt = Date.now();
      player.stalledSince = 0;
      updatePlayState();
    });
    audioEl.addEventListener('timeupdate', function () {
      player.lastProgressAt = Date.now();
      if (player.conn !== 'ok') updatePlayState();
    });
    audioEl.addEventListener('waiting', function () {
      if (player.wantPlay && !player.stalledSince) player.stalledSince = Date.now();
    });
    document.body.appendChild(audioEl);
    setupAudioGain();
    if ('mediaSession' in navigator) {
      try {
        navigator.mediaSession.setActionHandler('play', resumeAudio);
        navigator.mediaSession.setActionHandler('pause', pauseAudio);
        navigator.mediaSession.setActionHandler('stop', pauseAudio);
      } catch (e) { /* 浏览器不支持 */ }
    }
  }

  function setupAudioGain() {
    if (!audioEl) return;
    if (player.audioSourceEl === audioEl) { applyOutputGain(); return; }
    var AudioCtor = window.AudioContext || window.webkitAudioContext;
    if (!AudioCtor) {
      player.volumeBlocked = true;
      player.volumePercent = Math.min(player.volumePercent, 100);
      applyOutputGain();
      updateVolumeUI();
      return;
    }
    try {
      if (!player.audioCtx) player.audioCtx = new AudioCtor();
      if (!player.audioGain) {
        player.audioGain = player.audioCtx.createGain();
        player.audioGain.connect(player.audioCtx.destination);
      }
      if (player.audioSource) {
        try { player.audioSource.disconnect(); } catch (e) { /* 忽略 */ }
      }
      player.audioSource = player.audioCtx.createMediaElementSource(audioEl);
      player.audioSource.connect(player.audioGain);
      player.audioSourceEl = audioEl;
    } catch (e) {
      console.warn('[tmr] audio gain unavailable, falling back to element volume', e && e.message);
      player.volumeBlocked = true;
      player.volumeSource = null;
      player.audioSource = null;
      player.audioSourceEl = null;
      player.volumePercent = Math.min(player.volumePercent, 100);
    }
    applyOutputGain();
    updateVolumeUI();
  }

  function applyOutputGain() {
    if (!audioEl) return;
    if (player.audioGain && player.audioCtx && player.audioSourceEl === audioEl) {
      try {
        audioEl.volume = 1;
        player.audioGain.gain.value = Math.max(0, Math.min(2, player.volumePercent / 100));
      } catch (e) { /* 忽略 */ }
      return;
    }
    try { audioEl.volume = Math.max(0, Math.min(1, player.volumePercent / 100)); } catch (e) { /* 忽略 */ }
  }

  function resumeAudioContext() {
    if (!player.audioCtx || player.audioCtx.state !== 'suspended') return;
    try {
      var result = player.audioCtx.resume();
      if (result && result.catch) result.catch(function () { /* 等待下一次用户手势 */ });
    } catch (e) { /* 忽略 */ }
  }

  function updateVolumeUI() {
    var pop = $('[data-volume-pop]');
    if (!pop) return;
    pop.classList.toggle('open', !!ui.volumeOpen);
    var range = pop.querySelector('[data-volume-range]');
    if (range) {
      range.max = player.volumeBlocked ? '100' : '200';
      range.value = String(player.volumePercent);
    }
    var val = pop.querySelector('[data-volume-val]');
    if (val) val.textContent = player.volumePercent + '%';
    var note = pop.querySelector('[data-volume-note]');
    if (note) note.style.display = player.volumeBlocked ? '' : 'none';
  }

  function setVolumePercent(value) {
    var max = player.volumeBlocked ? 100 : 200;
    var pct = Math.round(Math.max(0, Math.min(max, Number(value) || 0)));
    player.volumePercent = pct;
    applyOutputGain();
    resumeAudioContext();
    updateVolumeUI();
    if (pct > 100 && !player.volumeWarned) {
      player.volumeWarned = true;
      toast(tr('player.volumeWarn'));
    }
  }

  function toggleVolumePop() {
    ui.volumeOpen = !ui.volumeOpen;
    updateVolumeUI();
  }

  function resetVolume() {
    setVolumePercent(100);
  }

  function updatePlayButton() {
    var btn = $('.play-btn');
    if (!btn) return;
    btn.classList.toggle('stop', player.playing);
    btn.innerHTML = icon(player.playing ? 'pause' : 'play');
    btn.setAttribute('aria-label', player.playing ? tr('play.m005') : tr('play.m006'));
  }

  function passwordPrompt(afterAuth) {
    if (typeof afterAuth === 'function') unlockAfterAuth = afterAuth;
    if ($('#pp')) return;
    openModal(
      modalHead(tr('play.m018'), tr('play.m019')) +
      '<div class="modal-body">' +
      '<div class="field"><label for="pp">' + tr('play.m020') + '</label><input class="input" id="pp" type="password" placeholder="' + tr('play.m021') + '"></div>' +
      '<p class="hint" id="pp-err" style="color:var(--danger);min-height:16px"></p>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('play.m022') + '</button><button class="btn btn-primary" data-action="play-unlock">' + tr('play.m023') + '</button></div>'
    );
  }

  function resumeAudio() {
    startAudio();
  }

  function destroyPlayer() {
    destroyHlsOnly();
    cancelCacheClear();
    cacheStopPrefetch();
    player.wantPlay = false;
    if (audioEl) {
      try { audioEl.pause(); } catch (e) { /* 忽略 */ }
      audioEl.removeAttribute('src');
      try { audioEl.load(); } catch (e) { /* 忽略 */ }
      try { audioEl.remove(); } catch (e) { /* 忽略 */ }
      audioEl = null;
    }
    if (player.audioSource) {
      try { player.audioSource.disconnect(); } catch (e) { /* 忽略 */ }
      player.audioSource = null;
    }
    player.audioSourceEl = null;
    player.playing = false;
    player.loading = false;
  }

  function leavePresence() {
    try {
      fetch('/api/listen/leave', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ tabId: TAB_ID }),
        keepalive: true
      });
    } catch (e) { /* 忽略 */ }
  }

  function teardownPlayer() {
    resetCacheRetry();
    releasePlayOwner();
    closePlayEvents();
    destroyPlayer();
    clearMediaSession();
    clearTimeout(ui.idleTimer);
    ui.idleTimer = null;
    ui.idleHidden = false;
    ui.dockActive = false;
    playTabUnregister();
    leavePresence();
  }

  /* ---------- 浏览器本地缓存 ---------- */

  function readLocalCacheSettings() {
    try {
      var raw = JSON.parse(localStorage.getItem(LOCAL_CACHE_KEY) || '{}');
      localCache.enabled = raw.v === LOCAL_CACHE_VERSION ? !raw.disabled : true;
      localCache.memorySeconds = Math.max(30, Math.min(60, Number(raw.memorySeconds) || 60));
    } catch (e) {
      localCache.enabled = true;
      localCache.memorySeconds = 60;
    }
  }

  function writeLocalCacheSettings() {
    try {
      localStorage.setItem(LOCAL_CACHE_KEY, JSON.stringify({ v: LOCAL_CACHE_VERSION, disabled: !localCache.enabled, memorySeconds: localCache.memorySeconds }));
    } catch (e) { /* 忽略 */ }
  }

  function cacheBufferSeconds() {
    return localCache.enabled && localCache.supported ? localCache.memorySeconds : cacheTotalSec();
  }

  function cacheOpenDB() {
    if (!window.indexedDB) {
      localCache.supported = false;
      return Promise.reject(new Error('indexeddb unavailable'));
    }
    if (localCache.dbPromise) return localCache.dbPromise;
    localCache.dbPromise = new Promise(function (resolve, reject) {
      var req = indexedDB.open(CACHE_DB_NAME, CACHE_DB_VERSION);
      req.onupgradeneeded = function () {
        var db = req.result;
        if (!db.objectStoreNames.contains('files')) db.createObjectStore('files', { keyPath: 'url' });
        if (!db.objectStoreNames.contains('meta')) db.createObjectStore('meta', { keyPath: 'k' });
      };
      req.onsuccess = function () { resolve(req.result); };
      req.onerror = function () {
        localCache.dbPromise = null;
        localCache.supported = false;
        reject(req.error || new Error('indexeddb open failed'));
      };
    });
    return localCache.dbPromise;
  }

  function cacheFileGet(url) {
    return cacheOpenDB().then(function (db) {
      return new Promise(function (resolve, reject) {
        var req = db.transaction('files', 'readonly').objectStore('files').get(url);
        req.onsuccess = function () { resolve(req.result || null); };
        req.onerror = function () { reject(req.error); };
      });
    });
  }

  function cacheFilePut(rec) {
    return cacheOpenDB().then(function (db) {
      return new Promise(function (resolve, reject) {
        var tx = db.transaction('files', 'readwrite');
        tx.objectStore('files').put(rec);
        tx.oncomplete = function () { resolve(); };
        tx.onerror = function () { reject(tx.error); };
        tx.onabort = function () { reject(tx.error || new Error('indexeddb abort')); };
      });
    });
  }

  function cacheAllFiles() {
    return cacheOpenDB().then(function (db) {
      return new Promise(function (resolve, reject) {
        var req = db.transaction('files', 'readonly').objectStore('files').getAll();
        req.onsuccess = function () { resolve(req.result || []); };
        req.onerror = function () { reject(req.error); };
      });
    });
  }

  function cacheDeleteUrls(urls) {
    if (!urls.length) return Promise.resolve();
    return cacheOpenDB().then(function (db) {
      return new Promise(function (resolve, reject) {
        var tx = db.transaction('files', 'readwrite');
        var store = tx.objectStore('files');
        urls.forEach(function (url) { store.delete(url); });
        tx.oncomplete = function () { resolve(); };
        tx.onerror = function () { reject(tx.error); };
      });
    });
  }

  function cacheMetaGet(k) {
    return cacheOpenDB().then(function (db) {
      return new Promise(function (resolve, reject) {
        var req = db.transaction('meta', 'readonly').objectStore('meta').get(k);
        req.onsuccess = function () { resolve(req.result ? req.result.v : null); };
        req.onerror = function () { reject(req.error); };
      });
    });
  }

  function cacheMetaPut(k, v) {
    return cacheOpenDB().then(function (db) {
      return new Promise(function (resolve, reject) {
        var tx = db.transaction('meta', 'readwrite');
        tx.objectStore('meta').put({ k: k, v: v });
        tx.oncomplete = function () { resolve(); };
        tx.onerror = function () { reject(tx.error); };
      });
    });
  }

  function cacheClearStores() {
    return cacheOpenDB().then(function (db) {
      return new Promise(function (resolve, reject) {
        var tx = db.transaction(['files', 'meta'], 'readwrite');
        tx.objectStore('files').clear();
        tx.objectStore('meta').clear();
        tx.oncomplete = function () { resolve(); };
        tx.onerror = function () { reject(tx.error); };
      });
    });
  }

  function cacheKey(url) {
    try { return new URL(url, location.href).href; } catch (e) { return String(url || ''); }
  }

  function cacheTrackFromURL(url) {
    var match = String(url || '').match(/\/api\/segment\/([^/]+)\//);
    return match ? match[1] : '';
  }

  function cacheParseManifest(text, manifestUrl) {
    var lines = String(text || '').split(/\r?\n/);
    var seq = 0;
    var entries = [];
    var initUrls = [];
    var currentInit = '';
    var pendingDur = 0;
    var pendingDisc = false;
    var base = new URL(manifestUrl || '/api/stream/cache.m3u8', location.href).href;
    lines.forEach(function (line) {
      line = line.trim();
      if (!line) return;
      if (line.indexOf('#EXT-X-MEDIA-SEQUENCE:') === 0) {
        seq = Number(line.slice(line.indexOf(':') + 1)) || 0;
        return;
      }
      var mapMatch = line.match(/^#EXT-X-MAP:.*URI="([^"]+)"/);
      if (mapMatch) {
        currentInit = new URL(mapMatch[1], base).href;
        if (initUrls.indexOf(currentInit) < 0) initUrls.push(currentInit);
        return;
      }
      if (line === '#EXT-X-DISCONTINUITY') {
        pendingDisc = true;
        return;
      }
      if (line.indexOf('#EXTINF:') === 0) {
        pendingDur = Number(line.slice(8).split(',')[0]) || 0;
        return;
      }
      if (line.charAt(0) === '#') return;
      var url = new URL(line, base).href;
      entries.push({
        url: url, sn: seq, dur: pendingDur, initUrl: currentInit,
        trackId: cacheTrackFromURL(url), discontinuity: pendingDisc
      });
      seq += 1;
      pendingDur = 0;
      pendingDisc = false;
    });
    var totalSec = 0;
    entries.forEach(function (entry) { totalSec += entry.dur; });
    return {
      url: base, text: String(text || ''), firstSeq: entries.length ? entries[0].sn : 0,
      lastSeq: entries.length ? entries[entries.length - 1].sn : 0,
      entries: entries, initUrls: initUrls, totalSec: totalSec
    };
  }

  function cacheEntryForURL(url) {
    var state = localCache.state;
    if (!state) return null;
    var key = cacheKey(url);
    for (var i = 0; i < state.entries.length; i++) {
      if (state.entries[i].url === key) return state.entries[i];
    }
    return null;
  }

  function cacheStatsWrite() {
    localCache.stats.stored = localCache.stats.stored || 0;
    cacheMetaPut('stats', localCache.stats).catch(function () {});
  }

  function cacheRecountStats() {
    var now = Date.now();
    if (now - cacheStatsAt < 1500) return;
    cacheStatsAt = now;
    cacheAllFiles().then(function (files) {
      localCache.stats.stored = files.length;
      localCache.stats.bytes = files.reduce(function (sum, f) { return sum + (Number(f.bytes) || 0); }, 0);
      cacheStatsWrite();
      updateLocalCacheUI();
    }).catch(function () {});
  }

  function cacheQuotaCheck() {
    if (!navigator.storage || !navigator.storage.estimate) return Promise.resolve(true);
    return navigator.storage.estimate().then(function (est) {
      var quota = Number(est.quota) || 0;
      var usage = Number(est.usage) || 0;
      var cap = quota ? Math.min(quota * 0.6, CACHE_MAX_BYTES) : CACHE_MAX_BYTES;
      if (usage >= cap) {
        localCache.stats.degraded = true;
        cacheStopPrefetch();
        updateLocalCacheUI();
        return false;
      }
      return true;
    }).catch(function () { return true; });
  }

  function cacheAcceptManifest(parsed) {
    localCache.state = {
      url: parsed.url, firstSeq: parsed.firstSeq, lastSeq: parsed.lastSeq,
      entries: parsed.entries, initUrls: parsed.initUrls, totalSec: parsed.totalSec, updatedAt: Date.now()
    };
    localCache.stats.total = parsed.entries.length + parsed.initUrls.length;
    cacheMetaPut('manifest', { url: parsed.url, text: parsed.text, at: Date.now() }).catch(function () {});
    cacheMetaPut('state', localCache.state).catch(function () {});
    cachePruneWindow(parsed);
    cacheEnqueueManifest(parsed);
    updateLocalCacheUI();
  }

  function cacheManifestArrived(text, url) {
    if (!localCache.enabled || !localCache.supported) return;
    var parsed = cacheParseManifest(text, url);
    if (!parsed.entries.length) return;
    cacheAcceptManifest(parsed);
  }

  function cachePruneWindow(parsed) {
    var now = Date.now();
    if (now - cacheWindowPruneAt < 8000) return;
    cacheWindowPruneAt = now;
    var keep = {};
    parsed.entries.forEach(function (entry) { keep[entry.url] = true; });
    parsed.initUrls.forEach(function (url) { keep[url] = true; });
    if (localCache.prefetch) {
      localCache.prefetch.queue = localCache.prefetch.queue.filter(function (item) { return keep[item.url]; });
      var queued = {};
      localCache.prefetch.queue.forEach(function (item) { queued[item.url] = true; });
      localCache.prefetch.queued = queued;
    }
    cacheAllFiles().then(function (files) {
      var dropped = files.filter(function (f) { return !keep[f.url]; });
      var drop = dropped.map(function (f) { return f.url; });
      if (drop.length) {
        var bytes = dropped.reduce(function (sum, f) { return sum + (Number(f.bytes) || 0); }, 0);
        cacheDeleteUrls(drop).then(function () {
          localCache.stats.stored = Math.max(0, (localCache.stats.stored || 0) - drop.length);
          localCache.stats.bytes = Math.max(0, (localCache.stats.bytes || 0) - bytes);
          cacheStatsWrite();
          updateLocalCacheUI();
        }).catch(function () {});
      }
    }).catch(function () {});
  }

  function cachePrunePlayed(sn) {
    if (!sn) return;
    var now = Date.now();
    if (now - cachePruneAt < 30000) return;
    cachePruneAt = now;
    cacheAllFiles().then(function (files) {
      var drop = [];
      var redo = [];
      var liveTracks = {};
      files.forEach(function (f) {
        if (f.kind === 'seg' && Number(f.seq) < sn - 2) { drop.push(f.url); redo.push(f); return; }
        if (f.kind === 'seg') liveTracks[f.trackId] = true;
      });
      files.forEach(function (f) {
        if (f.kind === 'init' && !liveTracks[f.trackId]) { drop.push(f.url); redo.push(f); }
      });
      if (drop.length) {
        var bytes = redo.reduce(function (sum, f) { return sum + (Number(f.bytes) || 0); }, 0);
        cacheDeleteUrls(drop).then(function () {
          localCache.stats.stored = Math.max(0, (localCache.stats.stored || 0) - drop.length);
          localCache.stats.bytes = Math.max(0, (localCache.stats.bytes || 0) - bytes);
          cacheStatsWrite();
          updateLocalCacheUI();
        }).catch(function () {});
      }
    }).catch(function () {});
  }

  function cacheEnqueueManifest(parsed) {
    if (!localCache.enabled || !localCache.supported || !parsed || localCache.stats.degraded) return;
    if (!localCache.prefetch) {
      localCache.prefetch = { queue: [], queued: {}, running: false, generation: localCache.gen };
    }
    var pf = localCache.prefetch;
    var seen = {};
    function push(url, kind, entry) {
      if (!url || seen[url] || pf.queued[url]) return;
      seen[url] = true;
      pf.queued[url] = true;
      pf.queue.push({
        url: url, kind: kind, trackId: entry ? entry.trackId : cacheTrackFromURL(url),
        seq: entry ? entry.sn : 0, dur: entry ? entry.dur : 0
      });
    }
    var budget = cacheTotalSec();
    var used = 0;
    var includeInits = {};
    parsed.entries.forEach(function (entry) {
      if (player.lastFragSN && entry.sn <= player.lastFragSN) return;
      if (used >= budget) return;
      push(entry.url, 'seg', entry);
      used += Number(entry.dur) || 0;
      if (entry.initUrl) includeInits[entry.initUrl] = true;
    });
    parsed.initUrls.forEach(function (url) { if (!used || includeInits[url] || !parsed.entries.length) push(url, 'init', null); });
    localCache.active = true;
    cacheRunPrefetch();
  }

  function cacheRunPrefetch() {
    var pf = localCache.prefetch;
    if (!pf || pf.running || !localCache.active || !localCache.enabled) return;
    if (player.conn === 'offline' || navigator.onLine === false) return;
    pf.running = true;
    pf.generation = localCache.gen;
    var gen = localCache.gen;
    var workers = [];
    for (var w = 0; w < 3; w++) workers.push(cachePrefetchWorker(gen));
    Promise.all(workers).then(function () {
      if (pf.generation === gen) pf.running = false;
      if (localCache.active && pf.queue.length && pf.generation === gen && player.conn !== 'offline' && navigator.onLine !== false) cacheRunPrefetch();
    }).catch(function () {
      if (pf.generation === gen) pf.running = false;
    });
  }

  async function cachePrefetchWorker(gen) {
    var pf = localCache.prefetch;
    while (pf && pf.generation === gen && localCache.gen === gen && localCache.active && localCache.enabled && pf.queue.length) {
      if (player.conn === 'offline' || navigator.onLine === false) return;
      var item = pf.queue.shift();
      if (!item) break;
      try {
        var existing = await cacheFileGet(cacheKey(item.url));
        if (!existing) {
          var clearToken = localStorage.getItem(CACHE_CLEAR_TOKEN) || '';
          var res = await fetch(item.url, { credentials: 'same-origin' });
          if (!res.ok) throw new Error('segment ' + res.status);
          var blob = await res.blob();
          if (localCache.gen !== gen || !localCache.active || (localStorage.getItem(CACHE_CLEAR_TOKEN) || '') !== clearToken) return;
          var rec = {
            url: item.url, trackId: item.trackId, kind: item.kind, seq: item.seq,
            dur: item.dur, blob: blob, bytes: blob.size, fetchedAt: Date.now()
          };
          await cacheFilePut(rec);
          if (localCache.gen !== gen || !localCache.active) {
            cacheDeleteUrls([rec.url]).catch(function () {});
            return;
          }
          cacheRecountStats();
          if (localCache.stats.stored % 20 === 0) {
            cacheStatsWrite();
            updateLocalCacheUI();
            if (!(await cacheQuotaCheck())) return;
          }
        }
      } catch (e) {
        localCache.stats.lastErr = String(e && e.message || e);
        if (e && (e.name === 'QuotaExceededError' || /quota/i.test(String(e.message || '')))) {
          localCache.stats.degraded = true;
          cacheStopPrefetch();
          updateLocalCacheUI();
        }
      }
      delete pf.queued[item.url];
    }
    cacheStatsWrite();
    updateLocalCacheUI();
  }

  function cacheStopPrefetch() {
    localCache.active = false;
    localCache.gen += 1;
    if (localCache.prefetch) {
      localCache.prefetch.queue = [];
      localCache.prefetch.queued = {};
      localCache.prefetch.running = false;
    }
  }

  function cacheResumePrefetch() {
    if (!localCache.enabled || !localCache.supported || !localCache.state) return;
    localCache.active = true;
    localCache.gen += 1;
    cacheEnqueueManifest(localCache.state);
  }

  function cacheStoredRemainingSec() {
    var st = localCache.state;
    if (!st || !st.entries || !st.entries.length) return 0;
    var sn = Number(player.lastFragSN) || 0;
    var total = 0;
    var found = false;
    for (var i = 0; i < st.entries.length; i++) {
      var entry = st.entries[i];
      if (!sn || entry.sn >= sn) {
        total += Number(entry.dur) || 0;
        found = true;
      }
    }
    return found ? Math.ceil(total) : Math.ceil(Number(st.totalSec) || 0);
  }

  function cacheBufferedAhead() {
    if (!audioEl || !audioEl.buffered || !audioEl.buffered.length) return 0;
    try {
      var t = audioEl.currentTime;
      for (var i = audioEl.buffered.length - 1; i >= 0; i--) {
        if (audioEl.buffered.start(i) <= t + 0.25 && audioEl.buffered.end(i) >= t) {
          return Math.max(0, audioEl.buffered.end(i) - t);
        }
      }
    } catch (e) { /* 忽略 */ }
    return 0;
  }

  function cacheUpdateFromFrag(frag) {
    if (!frag) return;
    if (frag.sn !== undefined) player.lastFragSN = Number(frag.sn) || player.lastFragSN;
    if (localCache.enabled && localCache.state) cachePrunePlayed(player.lastFragSN);
  }

  function cacheLoaderStats() {
    return {
      aborted: false, loaded: 0, retry: 0, total: 0, chunkCount: 0, bwEstimate: 2000000,
      loading: { start: 0, first: 0, end: 0 },
      parsing: { start: 0, end: 0 }, buffering: { start: 0, first: 0, end: 0 }
    };
  }

  function cacheMarkStats(stats, bytes, fromCache) {
    var now = performance.now();
    stats.loaded = bytes || 0;
    stats.total = bytes || 0;
    stats.chunkCount = 1;
    stats.loading.start = stats.loading.start || now;
    stats.loading.first = now;
    stats.loading.end = now;
    if (!fromCache) stats.bwEstimate = Math.max(200000, (bytes || 1) * 8);
  }

  function cacheManifestRequestURL(base) {
    if (player.mode !== 'cache') return base;
    var last = Number(player.lastFragSN) || 0;
    if (last <= 0) return base;
    var next = last + 1;
    try {
      var url = new URL(base, location.href);
      url.searchParams.set('fromSeq', String(next));
      return url.href;
    } catch (e) {
      return base + (base.indexOf('?') >= 0 ? '&' : '?') + 'fromSeq=' + next;
    }
  }

  function cacheLoaderError(callbacks, context, stats, code, text, httpStatus) {
    if (httpStatus) player.lastStreamStatus = httpStatus;
    stats.loading.end = performance.now();
    callbacks.onError({ url: context.url, code: code || 0, text: text || 'network error' }, context, null, stats);
  }

  function CachePlaylistLoader(config) {
    this.config = config || {};
    this.context = null;
    this.stats = cacheLoaderStats();
    this.dead = false;
    this.ctrl = null;
  }
  CachePlaylistLoader.prototype.load = function (context, config, callbacks) {
    var self = this;
    self.context = context;
    self.dead = false;
    player.lastStreamStatus = 0;
    self.stats = cacheLoaderStats();
    self.stats.loading.start = performance.now();
    if (self.ctrl) { try { self.ctrl.abort(); } catch (e) {} }
    self.ctrl = window.AbortController ? new AbortController() : null;
    function fromCache() {
      return cacheMetaGet('manifest').then(function (rec) {
        if (self.dead) return;
        if (!rec || !rec.text) return cacheLoaderError(callbacks, context, self.stats, 0, 'offline');
        cacheMarkStats(self.stats, rec.text.length, true);
        callbacks.onSuccess({ url: context.url, data: rec.text, code: 200 }, self.stats, context, null);
      }).catch(function () {
        if (!self.dead) cacheLoaderError(callbacks, context, self.stats, 0, 'offline');
      });
    }
    if (player.conn === 'offline' || navigator.onLine === false) {
      fromCache();
      return;
    }
    fetch(cacheManifestRequestURL(context.url), { credentials: 'same-origin', cache: 'no-store', signal: self.ctrl ? self.ctrl.signal : undefined })
      .then(function (res) {
        if (!res.ok) {
          var err = new Error('manifest ' + res.status);
          err.status = res.status;
          throw err;
        }
        return res.text();
      })
      .then(function (text) {
        if (self.dead) return;
        cacheMarkStats(self.stats, text.length, false);
        cacheManifestArrived(text, context.url);
        callbacks.onSuccess({ url: context.url, data: text, code: 200 }, self.stats, context, null);
      })
      .catch(function (e) {
        if (self.dead || (e && e.name === 'AbortError')) return;
        if (e && typeof e.status === 'number') {
          cacheLoaderError(callbacks, context, self.stats, 0, 'manifest ' + e.status, e.status);
          return;
        }
        if (e && e.name === 'TypeError') markOffline('manifest');
        fromCache();
      });
  };
  CachePlaylistLoader.prototype.abort = function () {
    this.dead = true;
    if (this.ctrl) { try { this.ctrl.abort(); } catch (e) {} }
  };
  CachePlaylistLoader.prototype.destroy = function () { this.abort(); };
  CachePlaylistLoader.prototype.getCacheAge = function () { return null; };
  CachePlaylistLoader.prototype.getResponseHeader = function () { return null; };

  function CacheFragmentLoader(config) {
    this.config = config || {};
    this.context = null;
    this.stats = cacheLoaderStats();
    this.dead = false;
    this.ctrl = null;
  }
  CacheFragmentLoader.prototype.load = function (context, config, callbacks) {
    var self = this;
    self.context = context;
    self.dead = false;
    self.stats = cacheLoaderStats();
    self.stats.loading.start = performance.now();
    if (self.ctrl) { try { self.ctrl.abort(); } catch (e) {} }
    self.ctrl = window.AbortController ? new AbortController() : null;
    function deliverFromCache() {
      return cacheFileGet(cacheKey(context.url)).then(function (rec) {
        if (self.dead || !rec || !rec.blob) return false;
        return rec.blob.arrayBuffer().then(function (buf) {
          if (self.dead) return true;
          player.lastStreamStatus = 0;
          cacheMarkStats(self.stats, buf.byteLength, true);
          callbacks.onSuccess({ url: context.url, data: buf, code: 200 }, self.stats, context, null);
          return true;
        });
      }).catch(function () { return false; });
    }
    function network() {
      return fetch(context.url, { credentials: 'same-origin', signal: self.ctrl ? self.ctrl.signal : undefined })
        .then(function (res) {
          if (!res.ok) {
            var err = new Error('segment ' + res.status);
            err.status = res.status;
            throw err;
          }
          return res.arrayBuffer();
        })
        .then(function (buf) {
          if (self.dead) return;
          if (localCache.enabled && localCache.active) {
            var entry = cacheEntryForURL(context.url);
            var kind = /\/init\.mp4$/.test(context.url) ? 'init' : 'seg';
            if (entry || kind === 'init') {
              var copy = buf.slice(0);
              cacheFilePut({
                url: cacheKey(context.url), trackId: cacheTrackFromURL(context.url), kind: kind,
                seq: entry ? entry.sn : 0, dur: entry ? entry.dur : 0,
                blob: new Blob([copy]), bytes: copy.byteLength, fetchedAt: Date.now()
              }).then(cacheRecountStats).catch(function () {});
            }
          }
          player.lastStreamStatus = 0;
          cacheMarkStats(self.stats, buf.byteLength, false);
          callbacks.onSuccess({ url: context.url, data: buf, code: 200 }, self.stats, context, null);
        })
        .catch(function (e) {
          if (self.dead || (e && e.name === 'AbortError')) return;
          if (e && typeof e.status === 'number') {
            cacheLoaderError(callbacks, context, self.stats, 0, 'segment ' + e.status, e.status);
            return;
          }
          if (e && e.name === 'TypeError') markOffline('fragment');
          return deliverFromCache().then(function (hit) {
            if (!hit && !self.dead) cacheLoaderError(callbacks, context, self.stats, 0, e && e.message || 'offline');
          });
        });
    }
    if (player.conn === 'offline' || navigator.onLine === false) {
      deliverFromCache().then(function (hit) {
        if (!hit && !self.dead) cacheLoaderError(callbacks, context, self.stats, 0, 'offline');
      });
      return;
    }
    network();
  };
  CacheFragmentLoader.prototype.abort = function () {
    this.dead = true;
    if (this.ctrl) { try { this.ctrl.abort(); } catch (e) {} }
  };
  CacheFragmentLoader.prototype.destroy = function () { this.abort(); };
  CacheFragmentLoader.prototype.getCacheAge = function () { return null; };
  CacheFragmentLoader.prototype.getResponseHeader = function () { return null; };

  /* ---------- 播放页 tab 注册与本地缓存清空 ---------- */

  function playChannel() {
    if (!playOwner.channel && window.BroadcastChannel) {
      try {
        playOwner.channel = new BroadcastChannel(PLAY_CHANNEL_NAME);
        playOwner.channel.onmessage = function (ev) { handlePlayMessage(ev && ev.data); };
      } catch (e) { playOwner.channel = null; }
    }
    return playOwner.channel;
  }

  function playSendMessage(msg) {
    msg = msg || {};
    if (!msg.nonce) msg.nonce = Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 10);
    msg.from = TAB_ID;
    try {
      var ch = playChannel();
      if (ch) ch.postMessage(msg);
    } catch (e) { /* 忽略 */ }
    try { localStorage.setItem(PLAY_KICK_KEY, JSON.stringify(msg)); } catch (e) { /* 忽略 */ }
  }

  function playOwnerRead() {
    try {
      var rec = JSON.parse(localStorage.getItem(PLAY_OWNER_KEY) || 'null');
      if (!rec || !rec.tabId) return null;
      if (Date.now() - (Number(rec.at) || 0) > PLAY_OWNER_TTL) return null;
      return rec;
    } catch (e) { return null; }
  }

  function playOwnerWrite() {
    if (!playOwner.held) return;
    try {
      localStorage.setItem(PLAY_OWNER_KEY, JSON.stringify({ tabId: TAB_ID, mode: player.mode, at: Date.now() }));
    } catch (e) { /* 忽略 */ }
  }

  function playOwnerHeartbeat() {
    if (playOwner.heartbeat) return;
    playOwner.heartbeat = setInterval(function () {
      if (!playOwner.held) { clearInterval(playOwner.heartbeat); playOwner.heartbeat = null; return; }
      playOwnerWrite();
    }, 4000);
  }

  function releasePlayOwner() {
    if (!playOwner.held) return;
    playOwner.held = false;
    if (playOwner.heartbeat) { clearInterval(playOwner.heartbeat); playOwner.heartbeat = null; }
    if (playOwner.release) {
      var release = playOwner.release;
      playOwner.release = null;
      try { release(); } catch (e) { /* 忽略 */ }
    }
    try {
      var rec = JSON.parse(localStorage.getItem(PLAY_OWNER_KEY) || 'null');
      if (!rec || !rec.tabId || rec.tabId === TAB_ID) localStorage.removeItem(PLAY_OWNER_KEY);
    } catch (e) { /* 忽略 */ }
  }

  function acquirePlayOwnerLock() {
    if (navigator.locks && navigator.locks.request) {
      return new Promise(function (resolve) {
        var finished = false;
        var releaseResolve = null;
        var releasePromise = new Promise(function (r) { releaseResolve = r; });
        function finish(ok) {
          if (finished) return;
          finished = true;
          resolve(!!ok);
        }
        try {
          navigator.locks.request(PLAY_LOCK_NAME, { mode: 'exclusive', ifAvailable: true }, function (lock) {
            if (!lock) { finish(false); return; }
            playOwner.held = true;
            playOwner.release = releaseResolve;
            playOwnerWrite();
            playOwnerHeartbeat();
            finish(true);
            return releasePromise;
          }).catch(function () { finish(false); });
        } catch (e) { finish(false); }
      });
    }
    var rec = playOwnerRead();
    if (rec && rec.tabId !== TAB_ID) return Promise.resolve(false);
    playOwner.held = true;
    playOwnerWrite();
    playOwnerHeartbeat();
    return Promise.resolve(true);
  }

  function queryPlayOwner() {
    var record = playOwnerRead();
    return new Promise(function (resolve) {
      var requestId = Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 8);
      var done = false;
      function finish(owner) {
        if (done) return;
        done = true;
        delete playOwner.queryWaiters[requestId];
        clearTimeout(timer);
        resolve(owner || record || null);
      }
      var timer = setTimeout(function () { finish(record); }, 360);
      playOwner.queryWaiters[requestId] = finish;
      playSendMessage({ type: 'owner-query', requestId: requestId });
    });
  }

  function handlePlayMessage(msg) {
    if (!msg || !msg.from || msg.from === TAB_ID) return;
    if (msg.nonce && msg.nonce === playOwner.lastNonce) return;
    if (msg.nonce) playOwner.lastNonce = msg.nonce;
    if (msg.type === 'owner-query' && playOwner.held) {
      playSendMessage({ type: 'owner-state', to: msg.from, requestId: msg.requestId, tabId: TAB_ID, mode: player.mode });
      return;
    }
    if (msg.type === 'owner-state' && msg.to === TAB_ID) {
      var waiter = playOwner.queryWaiters[msg.requestId];
      if (waiter) waiter({ tabId: msg.tabId, mode: msg.mode, at: Date.now() });
      return;
    }
    if (msg.type === 'kick' && (msg.to === TAB_ID || msg.to === '*')) {
      handleKickedPlayTab(msg);
    }
  }

  async function handleKickedPlayTab(msg) {
    if (!playOwner.held && !player.wantPlay && !player.playing && !player.loading && !player.hls) return;
    player.startSeq += 1;
    player.wantPlay = false;
    player.loading = false;
    clearTimeout(player.retryTimer);
    player.retryTimer = null;
    player.retryCount = 0;
    destroyPlayer();
    if (msg.clearCache) {
      try { await clearLocalCache('kick'); } catch (e) { /* 忽略 */ }
    }
    releasePlayOwner();
    toast(tr('play.kickToast'));
    updatePlayButton();
    updateMediaSession();
    updatePlayState();
    playSendMessage({ type: 'kick-ack', to: msg.from, clearCache: !!msg.clearCache });
  }

  async function ensurePlaybackOwnership(seq) {
    if (playOwner.held) {
      playOwnerWrite();
      return true;
    }
    if (await acquirePlayOwnerLock()) {
      if (seq !== player.startSeq) { releasePlayOwner(); return false; }
      return true;
    }
    var owner = await queryPlayOwner();
    if (seq !== player.startSeq) return false;
    var ok = await new Promise(function (resolve) {
      confirmBox(tr('play.kickTitle'), tr('play.kickBody'), tr('play.kickConfirm'), true, function (value) {
        resolve(!!value);
      });
    });
    if (!ok || seq !== player.startSeq) return false;
    var clearCache = !!(owner && owner.mode === 'cache') || player.mode === 'cache';
    playSendMessage({ type: 'kick', to: (owner && owner.tabId) || '*', clearCache: clearCache });
    var deadline = Date.now() + 4000;
    var acquired = false;
    while (Date.now() < deadline) {
      if (seq !== player.startSeq) return false;
      if (await acquirePlayOwnerLock()) { acquired = true; break; }
      await new Promise(function (resolve) { setTimeout(resolve, 120); });
    }
    if (!acquired) {
      if (seq === player.startSeq) toast(tr('play.kickFailed'));
      return false;
    }
    if (clearCache) {
      try { await clearLocalCache('takeover'); } catch (e) { /* 忽略 */ }
    }
    if (seq !== player.startSeq) { releasePlayOwner(); return false; }
    playOwnerWrite();
    return true;
  }

  function playTabRead() {
    var tabs = {};
    try { tabs = JSON.parse(localStorage.getItem(PLAY_TABS_KEY) || '{}') || {}; } catch (e) { tabs = {}; }
    var now = Date.now();
    Object.keys(tabs).forEach(function (id) {
      if (now - (Number(tabs[id]) || 0) > CACHE_TAB_TTL) delete tabs[id];
    });
    return tabs;
  }

  function playTabWrite(tabs) {
    try { localStorage.setItem(PLAY_TABS_KEY, JSON.stringify(tabs)); } catch (e) { /* 忽略 */ }
  }

  function otherPlayTabs() {
    var tabs = playTabRead();
    delete tabs[TAB_ID];
    return Object.keys(tabs).length;
  }

  function playTabRegister() {
    var tabs = playTabRead();
    delete tabs[TAB_ID];
    var hadOthers = Object.keys(tabs).length > 0;
    tabs[TAB_ID] = Date.now();
    playTabWrite(tabs);
    playTabs.registered = true;
    if (!playTabs.timer) {
      playTabs.timer = setInterval(function () {
        if (routeName() !== 'play') return;
        var current = playTabRead();
        current[TAB_ID] = Date.now();
        playTabWrite(current);
      }, 5000);
    }
    return hadOthers;
  }

  function playTabUnregister() {
    var tabs = playTabRead();
    delete tabs[TAB_ID];
    playTabWrite(tabs);
    playTabs.registered = false;
    if (playTabs.timer) { clearInterval(playTabs.timer); playTabs.timer = null; }
    return Object.keys(tabs).length;
  }

  function cacheBroadcastClear() {
    try {
      localCache.clearToken = Date.now();
      localStorage.setItem(CACHE_CLEAR_TOKEN, String(localCache.clearToken));
    } catch (e) { /* 忽略 */ }
  }

  function cancelCacheClear() {
    if (cacheClear.timer) { clearInterval(cacheClear.timer); cacheClear.timer = null; }
    cacheClear.deadline = 0;
  }

  function scheduleCacheClear() {
    if (!localCache.enabled || !localCache.state || !(localCache.stats.stored > 0)) return;
    if (otherPlayTabs() > 0) return;
    cancelCacheClear();
    cacheClear.deadline = Date.now() + 15000;
    cacheClear.timer = setInterval(function () {
      if (!cacheClear.deadline) return;
      if (otherPlayTabs() > 0) {
        cancelCacheClear();
        updatePlayState();
        return;
      }
      if (Date.now() >= cacheClear.deadline) {
        cancelCacheClear();
        clearLocalCache('pause-timeout');
        updatePlayState();
      } else {
        updatePlayState();
      }
    }, 500);
  }

  function clearLocalCache(reason) {
    cancelCacheClear();
    cacheStopPrefetch();
    localCache.state = null;
    localCache.stats = { bytes: 0, stored: 0, total: 0, degraded: false };
    updateLocalCacheUI();
    if (reason !== 'tab' && reason !== 'pagehide') cacheBroadcastClear();
    return cacheClearStores().then(function () { updateLocalCacheUI(); }).catch(function () {});
  }

  function playTabEnter() {
    if (playTabs.registered) {
      playTabs.restore = false;
      return;
    }
    var hadOthers = playTabRegister();
    if (!hadOthers && !playTabs.restore) clearLocalCache('open-single');
    playTabs.restore = false;
  }

  function cacheHandleBoot() {
    readLocalCacheSettings();
    var pending = false;
    try {
      pending = localStorage.getItem(CACHE_CLEAR_PENDING) === '1';
    } catch (e) { /* 忽略 */ }
    var ready = pending ? cacheClearStores().then(function () {
      try { localStorage.removeItem(CACHE_CLEAR_PENDING); } catch (e) { /* 忽略 */ }
    }).catch(function () {}) : Promise.resolve();
    ready.then(function () {
      return cacheMetaGet('state');
    }).then(function (state) {
      if (state && state.entries) {
        localCache.state = state;
        localCache.stats.total = state.entries.length;
        updateLocalCacheUI();
      }
    }).catch(function () {});
    cacheMetaGet('stats').then(function (stats) {
      if (stats) {
        localCache.stats = stats;
        updateLocalCacheUI();
      }
    }).catch(function () {
      localCache.supported = false;
      updateLocalCacheUI();
    });
  }

  window.addEventListener('storage', function (e) {
    if (e.key === CACHE_CLEAR_TOKEN && e.newValue) {
      cacheStopPrefetch();
      localCache.state = null;
      localCache.stats = { bytes: 0, stored: 0, total: 0, degraded: false };
      updateLocalCacheUI();
    }
    if (e.key === PLAY_TABS_KEY) playTabRead();
    if (e.key === PLAY_KICK_KEY && e.newValue) {
      try { handlePlayMessage(JSON.parse(e.newValue)); } catch (err) { /* 忽略 */ }
    }
    if (e.key === LOCAL_CACHE_KEY) {
      readLocalCacheSettings();
      updateLocalCacheUI();
      refreshListenSettings();
    }
  });

  function destroyHlsOnly() {
    if (player.hls) {
      try { player.hls.destroy(); } catch (e) { /* 忽略 */ }
      player.hls = null;
    }
  }

  var hlsLoad = null;

  function ensureHls() {
    if (window.Hls) return Promise.resolve();
    if (hlsLoad) return hlsLoad;
    var src = (document.body && document.body.getAttribute('data-hls-src')) || '/vendor/hls.min.js';
    hlsLoad = new Promise(function (resolve, reject) {
      var script = document.createElement('script');
      script.src = src;
      script.async = true;
      script.onload = function () { resolve(); };
      script.onerror = function () {
        hlsLoad = null;
        reject(new Error('hls load failed'));
      };
      document.head.appendChild(script);
    });
    return hlsLoad;
  }

  function resetCacheRetry() {
    if (player.retryTimer) { clearTimeout(player.retryTimer); player.retryTimer = null; }
    player.retryCount = 0;
  }

  function stopForNoCurrent() {
    player.startSeq += 1;
    resetCacheRetry();
    destroyPlayer();
    releasePlayOwner();
    cancelCacheClear();
    state.current = emptyCurrent();
    state.cacheInfo = null;
    updatePlayButton();
    updateMediaSession();
    updatePlayState();
    if (routeName() === 'play') renderPlay();
    toast(tr('play.m051'));
  }

  function scheduleCacheNotReadyRecovery(seq) {
    if (seq !== player.startSeq || player.mode !== 'cache' || !player.wantPlay || routeName() !== 'play') return;
    if (player.retryTimer) return;
    if (player.retryCount >= 5) {
      player.retryCount = 0;
      player.loading = false;
      player.playing = false;
      player.wantPlay = false;
      releasePlayOwner();
      updatePlayButton();
      updateMediaSession();
      toast(tr('play.m044'));
      return;
    }
    var delays = [150, 350, 800, 1500, 2500];
    var delay = delays[Math.min(player.retryCount, delays.length - 1)];
    player.retryCount += 1;
    player.retryTimer = setTimeout(function () {
      player.retryTimer = null;
      if (seq !== player.startSeq || player.mode !== 'cache' || !player.wantPlay || routeName() !== 'play') return;
      pingPlay();
      rebuildCacheStream();
    }, delay);
  }

  function attachHls(mode, url, segmentCount) {
    if (!window.Hls || !Hls.isSupported()) {
      audioEl.src = url;
      return null;
    }
    var bufferSec = cacheBufferSeconds();
    var cfg;
    if (mode === 'cache') {
      cfg = {
        startPosition: 0,
        liveSyncDurationCount: segmentCount + 2,
        maxBufferLength: bufferSec + 15,
        maxMaxBufferLength: bufferSec + 60,
        backBufferLength: 15,
        enableWorker: true,
        manifestLoadingMaxRetry: 6,
        levelLoadingMaxRetry: 6,
        fragLoadingMaxRetry: 8,
        manifestLoadingMaxRetryTimeout: 8000,
        fragLoadingMaxRetryTimeout: 8000
      };
      cfg.pLoader = CachePlaylistLoader;
      if (localCache.enabled && localCache.supported) {
        cfg.fLoader = CacheFragmentLoader;
      }
    } else {
      cfg = {
        liveSyncDurationCount: segmentCount,
        liveMaxLatencyDurationCount: segmentCount + 2,
        maxBufferLength: 30,
        backBufferLength: 30,
        enableWorker: true
      };
    }
    var hls = new Hls(cfg);
    hls.on(Hls.Events.MANIFEST_PARSED, function () {
      if (!audioEl) return;
      audioEl.play().catch(function () {
        player.playing = false;
        player.wantPlay = false;
        updatePlayButton();
        updateMediaSession();
      });
    });
    hls.on(Hls.Events.FRAG_CHANGED, function (_, data) {
      cacheUpdateFromFrag(data && data.frag);
    });
    hls.on(Hls.Events.ERROR, function (_, data) {
      if (!data || !data.fatal || player.hls !== hls) return;
      var status = data.response && data.response.code ? data.response.code : (player.lastStreamStatus || 0);
      player.lastStreamStatus = 0;
      var manifestError = /manifest|level/i.test(String(data.details || ''));
      if (mode === 'cache' && data.type === Hls.ErrorTypes.NETWORK_ERROR) {
        if (status === 409) { scheduleCacheNotReadyRecovery(player.startSeq); return; }
        if (status === 404 && manifestError) { stopForNoCurrent(); return; }
        if (status === 404) { scheduleCacheNotReadyRecovery(player.startSeq); return; }
        if (status === 410) {
          player.lastFragSN = 0;
          if (!player.resumeNotified) {
            player.resumeNotified = true;
            toast(tr('play.resumeFallback'));
          }
          scheduleCacheNotReadyRecovery(player.startSeq);
          return;
        }
        if (status === 401) {
          player.loading = false;
          player.wantPlay = false;
          player.playing = false;
          player.unlocked = false;
          releasePlayOwner();
          closePlayEvents();
          updatePlayButton();
          updateMediaSession();
          passwordPrompt();
          return;
        }
        if (!status) {
          markOffline(data.details || 'network');
          console.warn('[tmr] cache stream network error, keeping player', data.details);
          return;
        }
      }
      console.error('[tmr] hls fatal', data.type, data.details, status, data.error && data.error.message);
      player.playing = false;
      player.wantPlay = false;
      player.loading = false;
      resetCacheRetry();
      releasePlayOwner();
      updatePlayButton();
      updateMediaSession();
      toast(status ? tr('play.m078', { code: status }) : tr('play.m052'));
    });
    hls.attachMedia(audioEl);
    hls.loadSource(url);
    player.hls = hls;
    return hls;
  }

  async function startAudio() {
    if (state.settings.playPasswordOn && !player.unlocked) { passwordPrompt(); return; }
    if (!state.current || !state.current.trackId) { toast(tr('play.m051')); return; }
    if (player.loading) return;
    resumeAudioContext();
    var seq = ++player.startSeq;
    player.loading = true;
    player.wantPlay = true;
    resetCacheRetry();
    player.lastStreamStatus = 0;
    cancelCacheClear();
    var mode = player.mode === 'cache' ? 'cache' : 'live';
    try {
      if (mode === 'cache' && !cacheIsReady()) throw new Error(tr('play.m044'));
      var owned = await ensurePlaybackOwnership(seq);
      if (!owned) {
        if (seq === player.startSeq) {
          player.loading = false;
          player.wantPlay = false;
          updatePlayButton();
          updateMediaSession();
        }
        return;
      }
      if (seq !== player.startSeq) return;
      var streamURL = '/api/stream/' + mode + '.m3u8';
      var head = await fetch(streamURL, { method: 'HEAD', credentials: 'same-origin', cache: 'no-store' });
      if (seq !== player.startSeq) return;
      if (head.status === 401) {
        player.loading = false;
        player.wantPlay = false;
        player.unlocked = false;
        releasePlayOwner();
        passwordPrompt();
        return;
      }
      if (!head.ok) {
        var data = null;
        if (head.status !== 404 && head.status !== 409 && head.status !== 410) {
          try {
            var errorRes = await fetch(streamURL, { credentials: 'same-origin', cache: 'no-store' });
            data = await errorRes.json();
          } catch (e) { /* 回退到状态码提示 */ }
        }
        if (seq !== player.startSeq) return;
        var fallback = head.status === 404 ? tr('play.m051') : head.status === 409 ? tr('play.m044') : tr('play.m052');
        throw new Error(apiErrorMessage(data, fallback));
      }
      var segmentCount = Number(head.headers.get('X-TMR-Segments')) || 3;
      try { await ensureHls(); } catch (e) { console.warn('[tmr] hls load failed', e && e.message); }
      if (seq !== player.startSeq) return;
      destroyPlayer();
      ensureAudio();
      player.loading = true;
      player.wantPlay = true;
      player.offlineNotified = false;
      player.conn = navigator.onLine === false ? 'offline' : 'ok';
      player.offlineSince = player.conn === 'offline' ? Date.now() : 0;
      player.lastFragSN = 0;
      player.resumeNotified = false;
      player.rebuildAt = 0;
      player.cacheSession = mode === 'cache' && localCache.enabled;
      var url = '/api/stream/' + mode + '.m3u8';
      attachHls(mode, url, segmentCount);
      if (!player.hls) {
        audioEl.play().catch(function () {
          player.playing = false;
          player.wantPlay = false;
          releasePlayOwner();
          updatePlayButton();
        });
      }
      player.playing = true;
      player.loading = false;
      updatePlayButton();
      updateMediaSession();
      updatePlayState();
      if (mode === 'cache' && localCache.enabled) cacheResumePrefetch();
    } catch (e) {
      if (seq !== player.startSeq) return;
      player.loading = false;
      player.playing = false;
      player.wantPlay = false;
      releasePlayOwner();
      updatePlayButton();
      updateMediaSession();
      toast(e.message || tr('play.m052'));
    }
  }

  function markOffline(reason) {
    if (player.mode !== 'cache') return;
    if (player.conn !== 'offline') {
      player.conn = 'offline';
      if (!player.offlineSince) player.offlineSince = Date.now();
      player.nextProbeAt = 0;
      updatePlayState();
    }
    if (!player.offlineNotified) {
      player.offlineNotified = true;
      toast(tr('play.m056'));
    }
    if (!player.playing && player.wantPlay) {
      player.playing = true;
      updatePlayButton();
      updateMediaSession();
    }
    console.warn('[tmr] cache stream offline', reason || '');
  }

  function markOnline() {
    if (player.conn !== 'ok') {
      player.conn = 'ok';
      player.offlineSince = 0;
      player.nextProbeAt = 0;
      player.offlineNotified = false;
      updatePlayState();
    }
    if (localCache.active && localCache.prefetch && localCache.prefetch.queue.length) cacheRunPrefetch();
  }

  function probeStream() {
    if (player.mode !== 'cache' || !player.wantPlay || player.loading) return;
    var seq = player.startSeq;
    var ctrl = window.AbortController ? new AbortController() : null;
    var timer = setTimeout(function () { if (ctrl) ctrl.abort(); }, 3000);
    fetch('/api/stream/cache.m3u8', {
      method: 'HEAD', credentials: 'same-origin', cache: 'no-store',
      signal: ctrl ? ctrl.signal : undefined
    }).then(function (res) {
      clearTimeout(timer);
      if (seq !== player.startSeq || player.mode !== 'cache' || !player.wantPlay || routeName() !== 'play') return;
      if (res.ok) {
        player.probeFailures = 0;
        markOnline();
        recoverStream();
        return;
      }
      if (res.status === 401) return;
      player.probeFailures = 0;
      markOnline();
      if (res.status === 404) { stopForNoCurrent(); return; }
      if (res.status === 409) { scheduleCacheNotReadyRecovery(seq); return; }
      if (res.status === 410) {
        player.lastFragSN = 0;
        scheduleCacheNotReadyRecovery(seq);
      }
    }).catch(function () {
      clearTimeout(timer);
      if (seq !== player.startSeq || player.mode !== 'cache' || !player.wantPlay || routeName() !== 'play') return;
      player.probeFailures += 1;
      markOffline('probe');
    });
  }

  function recoverStream() {
    if (player.reconnectBusy || !player.wantPlay || player.mode !== 'cache') return;
    player.reconnectBusy = true;
    if (player.hls) {
      try { player.hls.startLoad(); } catch (e) { /* 忽略 */ }
    }
    if (audioEl && audioEl.paused) {
      audioEl.play().catch(function () {
        player.playing = false;
        player.wantPlay = false;
        updatePlayButton();
        updateMediaSession();
        toast(tr('play.m052'));
      });
    }
    setTimeout(function () {
      player.reconnectBusy = false;
      if (!player.wantPlay) return;
      if (Date.now() - player.rebuildAt < 20000) return;
      if (player.conn !== 'ok' || !player.lastProgressAt || Date.now() - player.lastProgressAt > 4000) {
        rebuildCacheStream();
      }
    }, 5000);
  }

  async function rebuildCacheStream() {
    if (!player.wantPlay || player.mode !== 'cache' || player.loading || routeName() !== 'play') return;
    var seq = player.startSeq;
    player.loading = true;
    player.rebuildAt = Date.now();
    try {
      var headURL = cacheManifestRequestURL('/api/stream/cache.m3u8');
      var head = await fetch(headURL, { method: 'HEAD', credentials: 'same-origin', cache: 'no-store' });
      if (seq !== player.startSeq || !player.wantPlay || player.mode !== 'cache') return;
      if (head.status === 401) {
        player.loading = false;
        player.wantPlay = false;
        player.playing = false;
        player.unlocked = false;
        releasePlayOwner();
        closePlayEvents();
        updatePlayButton();
        updateMediaSession();
        passwordPrompt();
        return;
      }
      if (head.status === 404) { player.loading = false; stopForNoCurrent(); return; }
      if (head.status === 409) { player.loading = false; scheduleCacheNotReadyRecovery(seq); return; }
      if (head.status === 410) {
        player.loading = false;
        player.lastFragSN = 0;
        if (!player.resumeNotified) {
          player.resumeNotified = true;
          toast(tr('play.resumeFallback'));
        }
        resetCacheRetry();
        player.retryTimer = setTimeout(function () {
          player.retryTimer = null;
          rebuildCacheStream();
        }, 60);
        return;
      }
      if (!head.ok) {
        player.loading = false;
        toast(tr('play.m078', { code: head.status }));
        return;
      }
      var segmentCount = Number(head.headers.get('X-TMR-Segments')) || 3;
      try { await ensureHls(); } catch (e) { console.warn('[tmr] hls load failed', e && e.message); }
      if (seq !== player.startSeq || !player.wantPlay || player.mode !== 'cache' || routeName() !== 'play') return;
      destroyHlsOnly();
      ensureAudio();
      player.loading = false;
      player.retryCount = 0;
      attachHls('cache', '/api/stream/cache.m3u8', segmentCount);
      player.playing = true;
      updatePlayButton();
      updateMediaSession();
      updatePlayState();
    } catch (e) {
      player.loading = false;
      if (seq !== player.startSeq || !player.wantPlay) return;
      if (e && e.name === 'TypeError') markOffline('rebuild');
      else toast(tr('play.m052'));
    }
  }

  function healthTick() {
    if (routeName() !== 'play' || player.mode !== 'cache') {
      updatePlayState();
      return;
    }
    var now = Date.now();
    if (audioEl) {
      var t = Number(audioEl.currentTime) || 0;
      if (player.wantPlay && Math.abs(t - player.lastTime) > 0.15) {
        player.lastProgressAt = now;
        player.stalledSince = 0;
        player.lastTime = t;
      } else if (!player.lastTime) {
        player.lastTime = t;
      }
    }
    var stalled = player.wantPlay && player.lastProgressAt && now - player.lastProgressAt > 1500;
    if (stalled && !player.stalledSince) player.stalledSince = now;
    if (!stalled) player.stalledSince = 0;
    if (player.wantPlay && (player.conn === 'offline' || stalled) && now >= player.nextProbeAt) {
      player.nextProbeAt = now + Math.min(2000 * (player.probeFailures + 1), 10000);
      probeStream();
    }
    if (player.conn === 'offline' || stalled) {
      player.playing = !!player.wantPlay;
      updatePlayButton();
    }
    updatePlayState();
  }

  window.addEventListener('online', function () {
    player.offlineNotified = false;
    player.nextProbeAt = 0;
    if (player.mode === 'cache' && player.wantPlay) probeStream();
  });

  window.addEventListener('offline', function () {
    markOffline('offline event');
  });

  function pauseAudio() {
    if (audioEl) {
      try { audioEl.pause(); } catch (e) { /* 忽略 */ }
    }
    if (player.hls && player.hls.stopLoad) {
      try { player.hls.stopLoad(); } catch (e) { /* 忽略 */ }
    }
    player.startSeq += 1;
    player.loading = false;
    player.playing = false;
    player.wantPlay = false;
    player.stalledSince = 0;
    resetCacheRetry();
    releasePlayOwner();
    cacheStopPrefetch();
    scheduleCacheClear();
    updatePlayButton();
    updateMediaSession();
    updatePlayState();
  }

  function closePlayEvents() {
    if (player.eventSource) {
      try { player.eventSource.close(); } catch (e) { /* 忽略 */ }
      player.eventSource = null;
    }
  }

  function connectPlayEvents() {
    if (player.eventSource || !window.EventSource || routeName() !== 'play') return;
    if (state.settings.playPasswordOn && !player.unlocked) return;
    var es = new EventSource('/api/listen/events');
    player.eventSource = es;
    es.addEventListener('stop', function (ev) {
      var data = null;
      try { data = JSON.parse(ev.data || '{}'); } catch (e) { data = null; }
      if (!data || !data.bootId) return;
      var seq = Number(data.stopSeq) || 0;
      if (player.controlBootId !== data.bootId) {
        player.controlBootId = data.bootId;
        player.stopSeq = seq;
        return;
      }
      if (seq <= player.stopSeq) return;
      player.stopSeq = seq;
      if (player.playing || player.wantPlay || player.loading) stopPlaybackFromServer();
    });
    es.onerror = function () {
      if (state.settings.playPasswordOn && !player.unlocked) closePlayEvents();
    };
  }

  function showPlaybackStoppedModal() {
    var body = modalHead(tr('playback.stoppedTitle'), tr('playback.stoppedBody')) +
      '<div class="modal-foot"><button class="btn btn-primary" data-action="modal-close">' + tr('playback.stoppedOk') + '</button></div>';
    if (document.querySelector('#veil-root .veil')) pushModal(body);
    else openModal(body);
  }

  function stopPlaybackFromServer() {
    var audible = !!(player.playing || player.wantPlay || player.loading || player.hls);
    player.startSeq++;
    resetCacheRetry();
    releasePlayOwner();
    destroyPlayer();
    scheduleCacheClear();
    state.current = emptyCurrent();
    updatePlayButton();
    updateMediaSession();
    updatePlayState();
    if (routeName() === 'play') renderPlay();
    if (audible) showPlaybackStoppedModal();
  }

  async function pingPlay() {
    try {
      var oldCacheID = state.cacheInfo && state.cacheInfo.position ? state.cacheInfo.position.trackId : '';
      var oldID = state.current && state.current.trackId;
      var wasActive = !!(player.playing || player.wantPlay || player.loading);
      var data = await api('/api/listen/ping', { method: 'POST', body: { mode: player.mode, tabId: TAB_ID } });
      var wasOffline = player.conn === 'offline';
      state.current = adaptCurrent(data.current);
      state.cacheInfo = data.cache || null;
      state.listenersCount = Number(data.listeners) || 0;
      player.unlocked = true;
      player.pingFailures = 0;
      if (wasOffline) markOnline();
      var globe = $('.online-globe b');
      if (globe) globe.textContent = state.listenersCount;
      var control = data.playback;
      var controlStop = false;
      if (control && control.bootId) {
        var seq = Number(control.stopSeq) || 0;
        if (!player.controlBootId) {
          player.controlBootId = control.bootId;
          player.stopSeq = seq;
        } else if (player.controlBootId !== control.bootId) {
          player.controlBootId = control.bootId;
          player.stopSeq = seq;
          if (wasActive && !state.current.trackId) controlStop = true;
        } else if (seq > player.stopSeq) {
          player.stopSeq = seq;
          if (wasActive) controlStop = true;
        }
      }
      if (wasActive && !state.current.trackId) controlStop = true;
      if (controlStop) {
        connectPlayEvents();
        stopPlaybackFromServer();
        return;
      }
      connectPlayEvents();
      var newCacheID = state.cacheInfo && state.cacheInfo.position ? state.cacheInfo.position.trackId : '';
      if (routeName() === 'play') {
        if (oldID !== state.current.trackId || oldCacheID !== newCacheID) renderPlay();
        else if (ui.metaMode !== player.mode) {
          updatePlayTop();
          ui.metaMode = player.mode;
        }
      }
      if (wasOffline && player.wantPlay) recoverStream();
      updateMediaSession();
      var cacheStatus = $('#cache-status');
      if (cacheStatus) cacheStatus.textContent = cacheHint();
      updatePlayState();
    } catch (e) {
      if (e.status === 401 && state.settings.playPasswordOn) {
        player.unlocked = false;
        closePlayEvents();
      }
      if (player.mode === 'cache' && player.wantPlay && e.status !== 401 && typeof e.status !== 'number') {
        player.pingFailures += 1;
        if (player.pingFailures >= 2) markOffline('ping');
      }
    }
  }

  function defaultAboutMarkdown() {
    return [
      '# Tiny MusicRadio',
      '',
      tr('misc.m001'),
      '',
      '## ' + tr('misc.m002'),
      '- ' + tr('misc.m003'),
      '- ' + tr('misc.m004'),
      '- ' + tr('misc.m005'),
      '',
      '## ' + tr('misc.m006'),
      '- ' + tr('misc.m007') + ' 8 ' + tr('misc.m008'),
      '- ' + tr('misc.m009'),
      '',
      tr('misc.m010')
    ].join('\n');
  }
  var DEFAULT_ABOUT = defaultAboutMarkdown();

  /* ---------- 工具 ---------- */

  function $(sel, root) { return (root || document).querySelector(sel); }
  function $$(sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); }

  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  }

  function isEnglish() {
    return !!(window.TMR_I18N && window.TMR_I18N.currentLang && window.TMR_I18N.currentLang() === 'en');
  }

  function commaSep() { return isEnglish() ? ', ' : '，'; }
  function listSep() { return isEnglish() ? ', ' : '、'; }
  function endMark() { return isEnglish() ? '.' : '。'; }

  function cssUrl(u) {
    var value = String(u).replace(/["'(){}<>\\\n\r]/g, function (c) {
      return '%' + c.charCodeAt(0).toString(16).toUpperCase();
    });
    return 'url("' + value + '")';
  }

  function cssString(value) {
    return String(value).replace(/[\\"'\n\r{};<>()]/g, '');
  }

  function revokeBlobUrl(url) {
    if (!url || !/^blob:/i.test(url)) return;
    try { URL.revokeObjectURL(url); } catch (e) { /* 忽略 */ }
  }

  function cssUrlAttr(u) {
    var value = String(u).replace(/['"\\\n\r()]/g, function (c) {
      return '%' + c.charCodeAt(0).toString(16).toUpperCase();
    });
    return esc("url('" + value + "')");
  }

  function fmtDur(sec) {
    sec = Math.max(0, Math.round(sec));
    var m = Math.floor(sec / 60), s = sec % 60;
    return m + ':' + (s < 10 ? '0' : '') + s;
  }
  function fmtSize(mb) { return mb >= 1024 ? (mb / 1024).toFixed(1) + ' GB' : mb.toFixed(1) + ' MB'; }
  function fmtAgo(ms) {
    var d = Math.max(0, Date.now() - ms);
    var min = Math.floor(d / 60000);
    if (min < 1) return tr('tools.m001');
    if (min < 60) return min + ' ' + tr('tools.m002');
    var h = Math.floor(min / 60);
    if (h < 24) return h + ' ' + tr('tools.m003');
    return Math.floor(h / 24) + ' ' + tr('tools.m004');
  }
  function fmtClock(ms) {
    var tz = state.settings && state.settings.timezone ? state.settings.timezone : 'UTC';
    try {
      return new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone: tz }).format(new Date(ms));
    } catch (e) {
      var d = new Date(ms);
      return ('0' + d.getHours()).slice(-2) + ':' + ('0' + d.getMinutes()).slice(-2);
    }
  }
  var FALLBACK_TIMEZONES = ['UTC', 'Asia/Shanghai', 'Asia/Tokyo', 'Asia/Singapore', 'Asia/Kolkata', 'Europe/London', 'Europe/Berlin', 'Europe/Paris', 'America/New_York', 'America/Chicago', 'America/Denver', 'America/Los_Angeles', 'Australia/Sydney', 'Pacific/Auckland'];
  function browserTimeZone() {
    try { return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'; } catch (e) { return 'UTC'; }
  }
  function timeZoneOptions(selected) {
    var list = [];
    try { if (Intl.supportedValuesOf) list = Intl.supportedValuesOf('timeZone').slice(); } catch (e) { /* 旧浏览器回退 */ }
    if (!list.length) list = FALLBACK_TIMEZONES.slice();
    [browserTimeZone(), selected, 'UTC'].forEach(function (tz) {
      if (tz && list.indexOf(tz) < 0) list.push(tz);
    });
    return list.map(function (tz) {
      return '<option value="' + esc(tz) + '"' + (tz === selected ? ' selected' : '') + '>' + esc(tz) + '</option>';
    }).join('');
  }
  function uid() {
    return ('xxxxxx').replace(/x/g, function () { return Math.floor(Math.random() * 16).toString(16); });
  }

  var ICONS = {
    play: '<path d="M8 5v14l11-7z" fill="currentColor" stroke="none"/>',
    pause: '<path d="M8 5v14M16 5v14"/>',
    stop: '<rect x="7" y="7" width="10" height="10" rx="2" fill="currentColor" stroke="none"/>',
    history: '<path d="M3 12a9 9 0 1 0 3-6.7"/><path d="M3 4v5h5"/><path d="M12 7v5l3 2"/>',
    settings: '<path d="M4 7h9M17 7h3M4 17h3M11 17h9"/><circle cx="15" cy="7" r="2"/><circle cx="9" cy="17" r="2"/>',
    help: '<circle cx="12" cy="12" r="9"/><path d="M9.6 9.2a2.5 2.5 0 1 1 3.5 2.3c-.7.3-1.1 1-1.1 1.8v.2"/><path d="M12 17h.01"/>',
    user: '<circle cx="12" cy="8" r="4"/><path d="M4 21a8 8 0 0 1 16 0"/>',
    globe: '<circle cx="12" cy="12" r="9"/><path d="M3 12h18"/><path d="M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18"/>',
    folder: '<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>',
    list: '<path d="M8 6h13M8 12h13M8 18h13"/><circle cx="4" cy="6" r="1"/><circle cx="4" cy="12" r="1"/><circle cx="4" cy="18" r="1"/>',
    'panel-left': '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16"/>',
    layers: '<path d="M12 3 3 8l9 5 9-5-9-5z"/><path d="m3 13 9 5 9-5"/>',
    upload: '<path d="M12 16V4"/><path d="m7 9 5-5 5 5"/><path d="M4 20h16"/>',
    logout: '<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><path d="m16 17 5-5-5-5"/><path d="M21 12H9"/>',
    plus: '<path d="M12 5v14M5 12h14"/>',
    trash: '<path d="M4 7h16"/><path d="M10 11v6M14 11v6"/><path d="M6 7l1 13h10l1-13"/><path d="M9 7V4h6v3"/>',
    shuffle: '<path d="M16 3h5v5"/><path d="M4 20 21 3"/><path d="M21 16v5h-5"/><path d="m15 15 6 6"/><path d="m4 4 5 5"/>',
    chevron: '<path d="m9 6 6 6-6 6"/>',
    search: '<circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/>',
    key: '<circle cx="8" cy="15" r="4"/><path d="m11 12 9-9M17 6l3 3M14 9l2 2"/>',
    server: '<rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/>',
    refresh: '<path d="M21 12a9 9 0 1 1-3-6.7"/><path d="M21 4v5h-5"/>',
    x: '<path d="M6 6l12 12M18 6 6 18"/>',
    music: '<path d="M9 18V5l12-2v13"/><circle cx="6" cy="18" r="3"/><circle cx="18" cy="16" r="3"/>',
    external: '<path d="M14 4h6v6"/><path d="M20 4 10 14"/><path d="M20 14v5a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h5"/>',
    edit: '<path d="M4 20h4l10-10-4-4L4 16z"/><path d="m14 6 4 4"/>',
    move: '<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/><path d="M9 13h6"/><path d="m13 10 3 3-3 3"/>',
    volume: '<path d="M4 9v6h4l5 4V5L8 9z"/><path d="M16.5 8.5a5 5 0 0 1 0 7"/><path d="M19 6a8 8 0 0 1 0 12"/>',
    migrate: '<path d="M5 4v16M19 4v16"/><path d="M8 8h7"/><path d="m12 5 3 3-3 3"/><path d="M16 16H9"/><path d="m12 13-3 3 3 3"/>',
    copy: '<rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/>',
    menu: '<path d="M4 7h16M4 12h16M4 17h16"/>',
    more: '<circle cx="5" cy="12" r="1.4" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.4" fill="currentColor" stroke="none"/><circle cx="19" cy="12" r="1.4" fill="currentColor" stroke="none"/>',
    up: '<path d="M12 19V5"/><path d="m6 11 6-6 6 6"/>',
    down: '<path d="M12 5v14"/><path d="m18 13-6 6-6-6"/>',
    image: '<rect x="3" y="4" width="18" height="16" rx="2"/><circle cx="9" cy="10" r="2"/><path d="m4 18 5-5 4 4 3-3 4 4"/>',
    type: '<path d="M4 6h16M12 6v13M8 19h8"/>',
    monitor: '<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M9 20h6M12 16v4"/>',
    radio: '<circle cx="12" cy="12" r="2"/><path d="M7.8 7.8a6 6 0 0 0 0 8.4M16.2 7.8a6 6 0 0 1 0 8.4"/><path d="M4.9 4.9a10 10 0 0 0 0 14.2M19.1 4.9a10 10 0 0 1 0 14.2"/>'
  };

  function icon(name, cls) {
    return '<svg' + (cls ? ' class="' + cls + '"' : '') + ' viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' + (ICONS[name] || '') + '</svg>';
  }

  /* ---------- 演示数据 ---------- */

  function seed() {
    var now = Date.now();
    var D = function (min) { return now - min * 60000; };
    var raw = [
      ['夜航西飞', '林间电台', '夜行', 'default', 248, 128, 3.9, D(320)],
      ['雨停之后', '慢速列车', '单曲', 'default', 202, 128, 3.2, D(280)],
      ['城市边缘', '低空飞行', '城市边缘', 'default', 286, 192, 6.8, D(240)],
      ['蓝色房间', '玻璃海', '蓝色房间', 'A', 231, 128, 3.7, D(210)],
      ['北纬三十度', '纸飞机', '远方', 'A', 264, 128, 4.2, D(190)],
      ['黄昏唱片', '木地板', '黄昏唱片', 'A/2024', 219, 96, 2.6, D(170)],
      ['静默信号', '白噪', '静默信号', 'A/2024', 305, 128, 4.9, D(150)],
      ['晨雾中的桥', '远处', '晨雾', 'B', 277, 128, 4.4, D(130)],
      ['慢速列车', '林间电台', '夜行', 'B', 243, 128, 3.9, D(110)],
      ['风的形状', '苏打水', '单曲', 'B', 198, 128, 3.2, D(95)],
      ['午夜便利店', '低空飞行', '城市边缘', 'C', 254, 128, 4.1, D(80)],
      ['旧磁带', '纸飞机', '远方', 'C', 226, 192, 5.4, D(65)],
      ['潮汐表', '玻璃海', '蓝色房间', 'C', 288, 128, 4.6, D(50)],
      ['无名之夜', '白噪', '静默信号', 'C', 211, 128, 3.4, D(35)]
    ];
    var tracks = raw.map(function (t, i) {
      return { id: 't' + (i + 1), title: t[0], artist: t[1], album: t[2], dir: t[3], duration: t[4], bitrate: t[5], size: t[6], addedAt: t[7] };
    });

    function item(trackId, aliasTitle) {
      return { trackId: trackId, aliasTitle: aliasTitle || '', aliasArtist: '', aliasAlbum: '', showTitle: true, showArtist: true, showAlbum: false };
    }

    return {
      version: 1,
      brand: DEFAULT_BRAND,
      admin: { setup: false, username: '' },
      loggedIn: false,
      playMode: 'live',
      playUnlocked: false,
      settings: {
        bitrate: 128,
        cacheSeconds: 180,
        cacheExtended: false,
        cacheMode: 'deferred',
        playPasswordOn: false,
        autoShuffle: true,
        shuffleResetOnQueueChange: true,
        shuffleAfter: 0,
        keepOriginal: false,
        keepOriginalStorage: 'local',
        displayOrder: 'stacked',
        libraryColumns: { version: 3, artist: true, album: true, bitrate: true, duration: true, addedAt: false, storage: false },
        language: DEFAULT_LANG,
        timezone: 'UTC',
        motion: true,
        showAdmin: true,
        idleWakePx: 500,
        sidebarWidth: 224,
        dock: {
          alwaysActive: false,
          active: { bgAlpha: 0.72, alpha: 1, scale: 1 },
          hidden: { bgAlpha: 0.34, alpha: 0.55, scale: 0.88, offsetY: 12 }
        },
        aboutMarkdown: DEFAULT_ABOUT,
        lowMemory: { sequentialImport: false, weakPasswordHash: false, limitGoMemory: false, ffmpegSingleThread: false, serialUploads: false, compactSqlite: false },
        storages: [
          { id: 'local', name: '', type: 'local', builtin: true, endpoint: '', bucket: '', region: '', accessKey: '', secretKey: '', url: '', username: '', password: '' }
        ],
        appearance: {
          mode: 'dark',
          font: { source: 'url', url: DEFAULT_FONT_URL, family: DEFAULT_FONT_FAMILY, dataUrl: '', fileName: '' },
          artwork: '',
          dark: { accent: '#ffb46b', playBg: '', adminBg: '' },
          light: { accent: '#b25a1f', playBg: '', adminBg: '' }
        }
      },
      onboarding: {
        step: 0,
        env: {
          checked: false,
          checking: false,
          ffmpeg: { path: '/usr/bin/ffmpeg', version: '7.1.5', ok: true },
          ffprobe: { path: '/usr/bin/ffprobe', version: '7.1.5', ok: true }
        }
      },
      dirs: [
        { id: 'default', name: 'default', parent: null },
        { id: 'A', name: 'A', parent: null },
        { id: 'A/2024', name: '2024', parent: 'A' },
        { id: 'B', name: 'B', parent: null },
        { id: 'C', name: 'C', parent: null }
      ],
      tracks: tracks,
      playlists: [
        { id: 'p1', name: '清晨慢速', items: [item('t1', '开场'), item('t8'), item('t2'), item('t10'), item('t13')] },
        { id: 'p2', name: '深夜电台', items: [item('t3'), item('t11', '两点后'), item('t6'), item('t14')] },
        { id: 'p3', name: '待整理', items: [] }
      ],
      queue: ['t5', 't9', 't1', 't12', 't3', 't8'].map(function (id) { return { trackId: id, title: '', artist: '', album: '' }; }),
      current: { playing: false, startedAt: 0, trackId: null, title: '', artist: '', album: '', offsetSec: 0 },
      streamStartedAt: 0,
      cacheReadyAt: 0,
      playCount: 0,
      history: [
        { trackId: 't7', at: D(38) }, { trackId: 't4', at: D(31) }, { trackId: 't13', at: D(24) },
        { trackId: 't2', at: D(18) }, { trackId: 't10', at: D(12) }, { trackId: 't6', at: D(6) }
      ],
      incoming: [
        { name: '新的早晨.flac', size: 42.6, status: 'pending', progress: 0, error: '' },
        { name: 'field-recording-03.wav', size: 118.2, status: 'pending', progress: 0, error: '' },
        { name: 'broken-tape.mp3', size: 8.4, status: 'failed', progress: 0, error: '无法解析音频流，文件可能损坏' }
      ]
    };
  }

  function merge(base, extra) {
    var out = {};
    Object.keys(base).forEach(function (k) { out[k] = base[k]; });
    if (extra) Object.keys(extra).forEach(function (k) { out[k] = extra[k]; });
    return out;
  }

  function clampNum(value, min, max, fallback) {
    var n = Number(value);
    if (!isFinite(n)) n = fallback;
    return Math.min(max, Math.max(min, n));
  }

  function storageDefaults(id, name, type, builtin) {
    return {
      id: id,
      name: name || '',
      type: type || 's3',
      builtin: !!builtin,
      endpoint: '',
      bucket: '',
      region: '',
      accessKey: '',
      secretKey: '',
      url: '',
      username: '',
      password: '',
      secretSet: false
    };
  }

  function storageByIdIn(list, id) {
    for (var i = 0; i < (list || []).length; i++) if (list[i].id === id) return list[i];
    return null;
  }

  function normalizeStorages(list, remote) {
    var out = [];
    if (Array.isArray(list)) {
      out = list.filter(function (s) { return s && typeof s.id === 'string'; }).map(function (s) {
        var base = storageDefaults(s.id, s.name, s.type, s.builtin);
        Object.keys(base).forEach(function (k) { if (s[k] != null) base[k] = s[k]; });
        return base;
      });
    } else if (remote && remote.type && remote.type !== 'none') {
      var type = remote.type === 'r2' || remote.type === 's3' || remote.type === 'webdav' ? remote.type : 's3';
      var legacy = storageDefaults('legacy_' + type, type.toUpperCase(), type, false);
      legacy.endpoint = remote.endpoint || '';
      legacy.bucket = remote.bucket || '';
      legacy.region = remote.region || '';
      legacy.accessKey = remote.accessKey || '';
      legacy.secretKey = remote.secretKey || '';
      legacy.url = remote.endpoint || '';
      out.push(legacy);
    }
    if (!storageByIdIn(out, 'local')) out.unshift(storageDefaults('local', '', 'local', true));
    return out;
  }

  function loadState() {
    try {
      var raw = localStorage.getItem(STORE_KEY);
      if (!raw) return null;
      var s = JSON.parse(raw);
      if (!s || s.version !== 1) return null;
      var base = seed();
      var settings = merge(base.settings, s.settings);
      var savedDock = (s.settings && s.settings.dock) || {};
      settings.dock = {
        alwaysActive: savedDock.alwaysActive === true,
        active: merge(base.settings.dock.active, savedDock.active),
        hidden: merge(base.settings.dock.hidden, savedDock.hidden)
      };
      if (!savedDock.active) {
        if (savedDock.bgAlpha != null) settings.dock.active.bgAlpha = savedDock.bgAlpha;
        if (savedDock.overallAlpha != null) settings.dock.active.alpha = savedDock.overallAlpha;
      }
      settings.dock.active.bgAlpha = clampNum(settings.dock.active.bgAlpha, 0.1, 0.95, 0.72);
      settings.dock.active.alpha = clampNum(settings.dock.active.alpha, 0.1, 1, 1);
      settings.dock.active.scale = clampNum(settings.dock.active.scale, 0.7, 1.1, 1);
      settings.dock.hidden.bgAlpha = clampNum(settings.dock.hidden.bgAlpha, 0.1, 0.95, 0.34);
      settings.dock.hidden.alpha = clampNum(settings.dock.hidden.alpha, 0.1, 1, 0.55);
      settings.dock.hidden.scale = clampNum(settings.dock.hidden.scale, 0.6, 1, 0.88);
      settings.dock.hidden.offsetY = clampNum(settings.dock.hidden.offsetY, 8, 24, 12);
      delete settings.dock.bgAlpha;
      delete settings.dock.overallAlpha;
      settings.showAdmin = settings.showAdmin !== false;
      settings.idleWakePx = clampNum(settings.idleWakePx, 100, 2000, 500);
      if (typeof settings.aboutMarkdown === 'string' && settings.aboutMarkdown.indexOf('底部图标依次是播放历史、播放设置、页面信息、管理入口。') >= 0) {
        settings.aboutMarkdown = DEFAULT_ABOUT;
      }
      settings.appearance = merge(base.settings.appearance, s.settings && s.settings.appearance);
      settings.appearance.font = merge(base.settings.appearance.font, s.settings && s.settings.appearance && s.settings.appearance.font);
      settings.appearance.dark = merge(base.settings.appearance.dark, s.settings && s.settings.appearance && s.settings.appearance.dark);
      settings.appearance.light = merge(base.settings.appearance.light, s.settings && s.settings.appearance && s.settings.appearance.light);
      settings.storages = normalizeStorages(s.settings && s.settings.storages, s.settings && s.settings.remote);
      settings.keepOriginalStorage = settings.keepOriginalStorage || 'local';
      if (!storageByIdIn(settings.storages, settings.keepOriginalStorage)) settings.keepOriginalStorage = 'local';
      if (['stacked', 'artist-title', 'title-artist', 'title-only'].indexOf(settings.displayOrder) < 0) settings.displayOrder = 'stacked';
      if (!window.TMR_I18N.packs[settings.language]) settings.language = DEFAULT_LANG;
      if (settings.cacheMode !== 'immediate') settings.cacheMode = 'deferred';
      settings.motion = settings.motion !== false;
      s.settings = settings;
      s.onboarding = merge(base.onboarding, s.onboarding);
      s.onboarding.env = merge(base.onboarding.env, s.onboarding && s.onboarding.env);
      s.onboarding.env.ffmpeg = merge(base.onboarding.env.ffmpeg, s.onboarding && s.onboarding.env && s.onboarding.env.ffmpeg);
      s.onboarding.env.ffprobe = merge(base.onboarding.env.ffprobe, s.onboarding && s.onboarding.env && s.onboarding.env.ffprobe);
      if (!s.brand) s.brand = DEFAULT_BRAND;
      if (!s.playMode) s.playMode = 'live';
      s.streamStartedAt = s.streamStartedAt || 0;
      s.cacheReadyAt = s.cacheReadyAt || 0;

      var oldQueue = Array.isArray(s.queue) ? s.queue : [];
      var cur = s.current || {};
      if (cur.trackId && oldQueue.length) {
        var first = typeof oldQueue[0] === 'string' ? oldQueue[0] : oldQueue[0].trackId;
        if (first === cur.trackId) oldQueue.shift();
      }
      if (!cur.trackId && cur.playing && oldQueue.length) {
        var head = oldQueue.shift();
        cur.trackId = typeof head === 'string' ? head : head.trackId;
      }
      s.queue = oldQueue.map(function (e) {
        if (typeof e === 'string') return { trackId: e, title: '', artist: '', album: '' };
        return { trackId: e.trackId, title: e.title || '', artist: e.artist || '', album: e.album || '' };
      }).filter(function (e) { return e.trackId; });
      s.current = { playing: !!cur.playing, startedAt: cur.startedAt || 0, trackId: cur.trackId || null, title: '', artist: '', album: '', offsetSec: Number(cur.offsetSec) || 0 };
      if (s.current.playing && !s.streamStartedAt) s.streamStartedAt = s.current.startedAt || Date.now();
      if (!s.cacheReadyAt) s.cacheReadyAt = Date.now();

      (s.playlists || []).forEach(function (p) {
        p.items = (p.items || []).map(function (it) {
          return {
            trackId: it.trackId,
            aliasTitle: it.aliasTitle != null ? it.aliasTitle : (it.alias || ''),
            aliasArtist: it.aliasArtist || '',
            aliasAlbum: it.aliasAlbum || '',
            showTitle: it.showTitle !== false,
            showArtist: it.showArtist !== false,
            showAlbum: it.showAlbum === true
          };
        });
      });
      (s.tracks || []).forEach(function (t) { if (!t.album) t.album = tr('misc.m011'); });
      return s;
    } catch (e) { return null; }
  }

  var state = emptyState();

  function emptyState() {
    return {
      version: 1,
      booted: false,
      brand: DEFAULT_BRAND,
      admin: { setup: false, username: '' },
      loggedIn: false,
      playMode: 'live',
      playUnlocked: false,
      playCount: 0,
      listenersCount: 0,
      lowMemory: { active: false, memoryLimitBytes: 0 },
      transfers: [],
      transfersSummary: { pending: 0, running: 0, failed: 0, done: 0 },
      transfersPaused: false,
      cacheInfo: null,
      settings: {
        bitrate: 128,
        cacheSeconds: 180,
        cacheExtended: false,
        cacheMode: 'deferred',
        playPasswordOn: false,
        autoShuffle: true,
        shuffleResetOnQueueChange: true,
        shuffleAfter: 0,
        keepOriginal: false,
        keepOriginalStorage: 'local',
        displayOrder: 'stacked',
        libraryColumns: { version: 3, artist: true, album: true, bitrate: true, duration: true, addedAt: false, storage: false },
        language: DEFAULT_LANG,
        timezone: 'UTC',
        motion: true,
        showAdmin: true,
        idleWakePx: 500,
        sidebarWidth: 224,
        dock: {
          alwaysActive: false,
          active: { bgAlpha: 0.72, alpha: 1, scale: 1 },
          hidden: { bgAlpha: 0.34, alpha: 0.55, scale: 0.88, offsetY: 12 }
        },
        aboutMarkdown: DEFAULT_ABOUT,
        lowMemory: { sequentialImport: false, weakPasswordHash: false, limitGoMemory: false, ffmpegSingleThread: false, serialUploads: false, compactSqlite: false },
        storages: [{ id: 'local', name: '', type: 'local', builtin: true, endpoint: '', bucket: '', region: '', accessKey: '', secretKey: '', url: '', username: '', password: '' }],
        appearance: {
          mode: 'dark',
          font: { source: 'url', url: DEFAULT_FONT_URL, family: DEFAULT_FONT_FAMILY, dataUrl: '', fileName: '' },
          artwork: '',
          dark: { accent: '#ffb46b', playBg: '', adminBg: '' },
          light: { accent: '#b25a1f', playBg: '', adminBg: '' }
        }
      },
      onboarding: { step: 0, env: { checked: false, checking: false, ffmpeg: {}, ffprobe: {} } },
      tracks: [],
      tracksTotal: 0,
      tracksTruncated: false,
      dirs: [],
      playlists: [],
      queue: [],
      current: { playing: false, startedAt: 0, trackId: null, title: '', artist: '', album: '', offsetSec: 0, durationMs: 0 },
      history: [],
      incoming: [],
      incomingFiles: [],
      streamStartedAt: 0,
      cacheReadyAt: 0
    };
  }

  function save() {
    /* 服务端为唯一数据源，本地不再持久化业务状态。 */
  }

  function trackById(id) {
    for (var i = 0; i < state.tracks.length; i++) if (state.tracks[i].id === id) return state.tracks[i];
    return null;
  }
  function playlistById(id) {
    if (id == null) return null;
    for (var i = 0; i < state.playlists.length; i++) if (String(state.playlists[i].id) === String(id)) return state.playlists[i];
    return null;
  }
  function settingsPathSet(key, val) {
    var parts = key.split('.');
    var obj = state.settings;
    for (var i = 0; i < parts.length - 1; i++) {
      if (!obj[parts[i]]) obj[parts[i]] = {};
      obj = obj[parts[i]];
    }
    obj[parts[parts.length - 1]] = val;
  }

  function storageById(id) {
    return storageByIdIn(state.settings.storages, id) || state.settings.storages[0];
  }
  function storageLabel(s) {
    if (!s) return 'local';
    if (s.type === 'local') return tr('misc.m012');
    return s.name || s.id || 'local';
  }
  function storageOptions() {
    return state.settings.storages.map(function (s) {
      return { id: s.id, label: s.type === 'local' ? tr('misc.m012') : storageLabel(s) + ' (' + s.id + ')' };
    });
  }

  function relLuminance(hex) {
    var m = String(hex || '').replace('#', '');
    if (m.length === 3) m = m.replace(/(.)/g, '$1$1');
    if (!/^[0-9a-f]{6}$/i.test(m)) return 0.5;
    function ch(v) {
      v = parseInt(v, 16) / 255;
      return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4);
    }
    return 0.2126 * ch(m.slice(0, 2)) + 0.7152 * ch(m.slice(2, 4)) + 0.0722 * ch(m.slice(4, 6));
  }
  function readableInk(hex) {
    return relLuminance(hex) > 0.28 ? '#201408' : '#ffffff';
  }

  function cacheTotalSec() { return Math.max(60, Number(state.settings.cacheSeconds) || 180); }
  function cacheRemainingSec() {
    if (!state.cacheInfo) return cacheTotalSec();
    return Math.max(0, Number(state.cacheInfo.remainingSeconds) || 0);
  }
  function cacheIsReady() {
    return !!(state.cacheInfo && state.cacheInfo.ready);
  }
  function fmtDur2(sec) {
    sec = Math.max(0, Math.round(Number(sec) || 0));
    var m = Math.floor(sec / 60);
    var s = sec % 60;
    return (m < 10 ? '0' : '') + m + ':' + (s < 10 ? '0' : '') + s;
  }
  function fmtPct(value) {
    var n = Number(value);
    if (!isFinite(n)) n = 0;
    return String(Math.round(n * 100) / 100);
  }
  function entryMeta(e) {
    if (!e || !e.trackId) return null;
    var t = trackById(e.trackId);
    if (!t) {
      var seconds = (Number(e.durationMs) || 0) / 1000;
      if (!e.title && !seconds) return null;
      return { title: e.title || '', artist: e.artist || '', album: e.album || '', track: { duration: seconds } };
    }
    return { title: e.title || t.title, artist: e.artist || t.artist, album: e.album || t.album, track: t };
  }
  function currentMeta() {
    if (!state.current || !state.current.trackId) return null;
    return { title: state.current.title, artist: state.current.artist, album: state.current.album, track: { duration: (Number(state.current.durationMs) || 0) / 1000 } };
  }
  function playMeta() {
    if (player.mode === 'cache' && state.cacheInfo && state.cacheInfo.position) {
      var pos = state.cacheInfo.position;
      return { title: pos.title || '', artist: pos.artist || '', album: pos.album || '' };
    }
    var m = currentMeta();
    if (!m) return null;
    return { title: m.title, artist: m.artist, album: m.album };
  }
  function updateMediaSession() {
    if (!('mediaSession' in navigator)) return;
    var meta = playMeta();
    if (!meta || !meta.title) {
      navigator.mediaSession.metadata = null;
      navigator.mediaSession.playbackState = 'none';
      return;
    }
    if (window.MediaMetadata) {
      var artwork = [];
      var art = state.settings && state.settings.appearance && state.settings.appearance.artwork;
      if (art) {
        try { artwork.push({ src: new URL(art, location.href).href }); } catch (e) { /* 忽略无效地址 */ }
      }
      navigator.mediaSession.metadata = new MediaMetadata({
        title: meta.title,
        artist: meta.artist || '',
        album: meta.album || '',
        artwork: artwork
      });
    }
    navigator.mediaSession.playbackState = player.playing ? 'playing' : 'paused';
  }
  function clearMediaSession() {
    if (!('mediaSession' in navigator)) return;
    navigator.mediaSession.metadata = null;
    navigator.mediaSession.playbackState = 'none';
  }

  var LISTENERS = [];

  var ui = {
    selected: {},
    libraryDir: 'default',
    search: '',
    metaMode: '',
    setupLang: '',
    artworkFile: null,
    playlistId: state.playlists[0] ? state.playlists[0].id : null,
    plSelected: {},
    plBatchMove: false,
    settingsTab: 'appearance',
    dragQueueIdx: null,
    dragPlIdx: null,
    refsTrack: null,
    dirModalId: null,
    originalInfo: null,
    originalPrep: null,
    originalTrack: null,
    retransMeta: null,
    retransQueue: null,
    transcodePending: {},
    transcodePolling: false,
    pickerTracks: null,
    picker: null,
    trackPickerSkip: true,
    bgTarget: null,
    bgMode: 'local',
    bgDelivery: 'direct',
    bgDraft: '',
    fontDraft: '',
    fontStatus: '',
    fontToken: 0,
    dockActive: false,
    dockEditState: 'active',
    idleHidden: false,
    idleTimer: null,
    wakeTravel: 0,
    lastPointerX: null,
    lastPointerY: null,
    suppressClick: false,
    suppressTimer: null,
    modalToken: 0,
    modalReturnFocus: null,
    volumeOpen: false,
    envChecking: false,
    storageEditId: null,
    storageDraft: null,
    storageTab: 'files',
    storageTabAnim: false,
    transferSelected: {},
    cleanupSelected: {},
    origSelected: {},
    origStorage: '',
    origSearch: '',
    origSort: 'added-desc',
    origMoveIds: null,
    storageSetup: false,
    setupStorageIndex: null,
    setupAccount: null,
    setupStorages: null,
    setupKeepOriginal: false,
    setupKeepStorage: 'local',
    importTimer: null,
    importSelected: {},
    incomingSelected: {},
    librarySort: 'added-desc',
    searchResults: null,
    searchTimer: null,
    route: '',
    routeSeq: 0,
    importTab: 'incoming',
    settingsTabAnim: false,
    importTabAnim: false,
    pages: {},
    queueDragging: false,
    plAddPicks: {},
    batchMode: { lib: false, pl: false, jobs: false, incoming: false, orig: false, transfer: false, cleanup: false },
    selAnchor: { lib: null, pl: null, jobs: null, incoming: null, orig: null, transfer: null, cleanup: null },
    sidePanels: { pl: false },
    tickTimer: null,
    queueCacheOriginal: 0,
    upload: null
  };
  try {
    var sideState = JSON.parse(localStorage.getItem('tmr.sidePanels') || '{}');
    ui.sidePanels.pl = !!sideState.pl;
  } catch (e) {}

  /* ---------- 分页 ---------- */

  var PAGE_SIZES = [10, 20, 50, 100, 200, 0];
  var PAGE_DEFAULT = 20;
  var PAGE_SIZE_STORE = 'tmr.pageSizes';
  var pageSizes = {};
  try { pageSizes = JSON.parse(localStorage.getItem(PAGE_SIZE_STORE) || '{}') || {}; } catch (e) { pageSizes = {}; }

  function pageSize(key) {
    var n = Number(pageSizes[key]);
    return PAGE_SIZES.indexOf(n) >= 0 ? n : PAGE_DEFAULT;
  }

  function setPageSize(key, size) {
    size = Number(size);
    if (PAGE_SIZES.indexOf(size) < 0) size = PAGE_DEFAULT;
    pageSizes[key] = size;
    try { localStorage.setItem(PAGE_SIZE_STORE, JSON.stringify(pageSizes)); } catch (e) {}
  }

  function pageInfo(key, total) {
    total = Math.max(0, Number(total) || 0);
    var size = pageSize(key);
    var pages = size ? Math.max(1, Math.ceil(total / size)) : 1;
    var page = Math.max(1, Math.min(Number(ui.pages[key]) || 1, pages));
    ui.pages[key] = page;
    var start = size ? (page - 1) * size : 0;
    var end = size ? Math.min(start + size, total) : total;
    return { key: key, page: page, size: size, pages: pages, start: start, end: end, total: total };
  }

  function pageData(key, items) {
    items = items || [];
    var info = pageInfo(key, items.length);
    return { items: items.slice(info.start, info.end), info: info };
  }

  function resetPage(key) {
    ui.pages[key] = 1;
  }

  function pagerHTML(key, total) {
    var info = pageInfo(key, total);
    if (!info.total) return '';
    var opts = PAGE_SIZES.map(function (n) {
      return '<option value="' + n + '"' + (n === info.size ? ' selected' : '') + '>' + (n || tr('pager.m006')) + '</option>';
    }).join('');
    return '<div class="pager" data-pager="' + key + '">' +
      '<span class="pager-meta">' + tr('pager.m002', { from: info.start + 1, to: info.end, total: info.total }) + '</span>' +
      '<div class="pager-controls">' +
      '<button class="btn btn-sm" data-action="page-prev" data-page-key="' + key + '"' + (info.page <= 1 ? ' disabled' : '') + '>' + tr('pager.m003') + '</button>' +
      '<span class="pager-page">' + tr('pager.m005', { page: info.page, pages: info.pages }) + '</span>' +
      '<button class="btn btn-sm" data-action="page-next" data-page-key="' + key + '"' + (info.page >= info.pages ? ' disabled' : '') + '>' + tr('pager.m004') + '</button>' +
      '<label class="pager-size"><span>' + tr('pager.m001') + '</span><select class="select" data-page-size="' + key + '">' + opts + '</select></label>' +
      '</div></div>';
  }

  function refreshPaged(key) {
    ui.selAnchor[key] = null;
    switch (key) {
      case 'library': refreshLibraryRows(); break;
      case 'originals': refreshOriginalsRows(); break;
      case 'importJobs':
      case 'importIncoming': renderImport(); break;
      case 'transfers': applyTransfers(); break;
      case 'cleanup': renderStoragePage(); break;
      case 'queue': renderQueue(); break;
      case 'playlists':
      case 'playlistItems': renderPlaylists(); break;
      case 'history': renderHistoryModal(); break;
      case 'listeners': renderListenersModal(); break;
      case 'queueAdd': renderQueueAddModal(); break;
      case 'playlistAdd': collectPlAddPicks(); renderPlaylistAddModal(); break;
      case 'playlistTargets': syncPickerState(); renderPlaylistPicker(); break;
    }
  }

  function changePage(key, page) {
    ui.pages[key] = page;
    refreshPaged(key);
  }

  /* ---------- 提示与弹层 ---------- */

  var toastTimer = null;
  function localizeServerText(text) {
    if (!text) return text;
    var lang = window.TMR_I18N && window.TMR_I18N.currentLang ? window.TMR_I18N.currentLang() : DEFAULT_LANG;
    if (lang !== 'en') return text;
    var s = String(text);
    var exact = {
      'WebDAV 使用 HTTP 且携带账号密码，凭据将以明文传输。': tr('warn.m001'),
      'S3 端点使用 HTTP 且携带访问密钥，凭据将以明文传输。': tr('warn.m002'),
      '数据已清空，但服务重启失败，请重启进程。': tr('warn.m003'),
      '远端传输队列不可用': tr('warn.m004'),
      '该曲目已有传输任务': tr('warn.m005'),
      '未命名音频': tr('warn.m006'),
      '原始文件不存在': tr('warn.m007')
    };
    if (exact[s]) return exact[s];
    var m;
    if ((m = s.match(/^远端原始文件删除失败：(.*)$/))) return tr('warn.m008', { detail: m[1] });
    if ((m = s.match(/^远端文件删除失败：(.*)$/))) return tr('warn.m009', { detail: m[1] });
    if ((m = s.match(/^读取存储设置失败：(.*)$/))) return tr('warn.m010', { detail: m[1] });
    if ((m = s.match(/^原始文件存储 (.+) 不存在$/))) return tr('warn.m011', { id: m[1] });
    if ((m = s.match(/^存储 (.+) 配置无效：(.*)$/))) return tr('warn.m012', { id: m[1], detail: m[2] });
    if ((m = s.match(/^存储 (.+) 列表失败：(.*)$/))) return tr('warn.m013', { id: m[1], detail: m[2] });
    if ((m = s.match(/^存储 (.+) 删除 (.+) 失败：(.*)$/))) return tr('warn.m015', { id: m[1], key: m[2], detail: m[3] });
    if ((m = s.match(/^从存储 (.+) 删除原始文件失败：(.*)$/))) return tr('warn.m014', { id: m[1], detail: m[2] });
    if ((m = s.match(/^原始文件处理失败：(.*)$/))) return tr('warn.m016', { detail: m[1] });
    if ((m = s.match(/^连接失败：(.*)$/))) return tr('warn.m017', { detail: m[1] });
    if ((m = s.match(/^读取远端列表失败：(.*)$/))) return tr('warn.m018', { detail: m[1] });
    return s;
  }

  function toast(msg) {
    var el = $('#toast');
    if (!el) return;
    el.textContent = localizeServerText(msg);
    el.classList.add('show');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { el.classList.remove('show'); }, 2400);
  }

  /* ---------- 批量选择 ---------- */

  function selectionMap(key) {
    if (key === 'lib') return ui.selected;
    if (key === 'orig') return ui.origSelected;
    if (key === 'pl') return ui.plSelected;
    if (key === 'jobs') return ui.importSelected;
    if (key === 'transfer') return ui.transferSelected;
    if (key === 'cleanup') return ui.cleanupSelected;
    return ui.incomingSelected;
  }
  function selIds(key) {
    return Object.keys(selectionMap(key));
  }
  function selCount(key) {
    return selIds(key).length;
  }
  function selRows(key) {
    return $$('[data-sel-key="' + key + '"]');
  }
  function updateBatchBody() {
    var any = Object.keys(ui.batchMode).some(function (key) { return !!ui.batchMode[key]; });
    document.body.classList.toggle('batch-active', any);
  }
  function batchbarHTML(key) {
    var count = selCount(key);
    var dis = count ? '' : ' disabled';
    var countText = '';
    var actions = '';
    if (key === 'lib') {
      countText = tr('library.m021') + ' ' + count + ' ' + tr('library.m022');
      actions = '<button class="btn btn-sm" data-action="batch-playlist"' + dis + '>' + icon('plus') + tr('library.m023') + '</button>' +
        '<button class="btn btn-sm btn-primary" data-action="batch-queue"' + dis + '>' + icon('layers') + tr('library.m024') + '</button>' +
        '<button class="btn btn-sm" data-action="batch-move"' + dis + '>' + icon('move') + tr('library.m150') + '</button>' +
        '<button class="btn btn-sm" data-action="batch-copy"' + dis + '>' + icon('copy') + tr('library.m152') + '</button>' +
        '<button class="btn btn-sm" data-action="batch-retranscode"' + dis + '>' + icon('refresh') + tr('library.m153') + '</button>' +
        '<button class="btn btn-sm btn-danger" data-action="batch-delete"' + dis + '>' + icon('trash') + tr('library.m085') + '</button>';
    } else if (key === 'orig') {
      countText = tr('storage.m079', { n: count });
      actions = '<button class="btn btn-sm btn-primary" data-action="orig-batch-move"' + dis + '>' + icon('migrate') + tr('storage.m075') + '</button>' +
        '<button class="btn btn-sm btn-danger" data-action="orig-batch-remove"' + dis + '>' + icon('trash') + tr('storage.m076') + '</button>';
    } else if (key === 'pl') {
      countText = tr('playlists.m062') + ' ' + count + ' ' + tr('playlists.m063');
      actions = '<button class="btn btn-sm" data-action="pl-batch-move"' + dis + '>' + icon('move') + tr('playlists.m064') + '</button>' +
        '<button class="btn btn-sm" data-action="pl-batch-copy"' + dis + '>' + icon('copy') + tr('playlists.m065') + '</button>' +
        '<button class="btn btn-sm btn-danger" data-action="pl-batch-remove"' + dis + '>' + icon('trash') + tr('playlists.m066') + '</button>';
    } else if (key === 'jobs') {
      countText = tr('import.m057') + ' ' + count + ' ' + tr('import.m038');
      actions = '<button class="btn btn-sm" data-action="import-pause"' + dis + '>' + icon('pause') + tr('import.m058') + '</button>' +
        '<button class="btn btn-sm" data-action="import-resume"' + dis + '>' + icon('play') + tr('import.m059') + '</button>' +
        '<button class="btn btn-sm btn-danger" data-action="import-delete"' + dis + '>' + icon('trash') + tr('import.m060') + '</button>';
    } else if (key === 'transfer') {
      countText = tr('storage.m109', { n: count });
      actions = '<button class="btn btn-sm btn-danger" data-action="transfer-remove-selected"' + dis + '>' + icon('trash') + tr('storage.m046') + '</button>';
    } else if (key === 'cleanup') {
      countText = tr('storage.m110', { n: count });
      actions = '<button class="btn btn-sm btn-primary" data-action="cleanup-retry-selected"' + dis + '>' + icon('refresh') + tr('storage.m089') + '</button>' +
        '<button class="btn btn-sm btn-danger" data-action="cleanup-remove-selected"' + dis + '>' + icon('trash') + tr('storage.m091') + '</button>';
    } else {
      countText = tr('select.m006') + ' ' + count + ' ' + tr('import.m087');
      actions = '<button class="btn btn-sm btn-danger" data-action="incoming-delete"' + dis + '>' + icon('trash') + tr('import.m090') + '</button>';
    }
    return '<div class="batchbar" data-batchbar="' + key + '">' +
      '<div class="batchbar-common"><b>' + countText + '</b><span class="grow"></span>' +
      '<button class="btn btn-sm btn-ghost" data-action="sel-all" data-key="' + key + '">' + tr('select.m002') + '</button>' +
      '<button class="btn btn-sm btn-ghost" data-action="sel-invert" data-key="' + key + '">' + tr('select.m003') + '</button>' +
      '<button class="btn btn-sm btn-ghost" data-action="sel-clear" data-key="' + key + '">' + tr('select.m004') + '</button>' +
      '<button class="btn btn-sm btn-ghost" data-action="batch-exit" data-key="' + key + '">' + tr('select.m005') + '</button></div>' +
      '<div class="batchbar-actions">' + actions + '</div></div>';
  }
  function batchbarSlot(key) {
    return ui.batchMode[key] ? batchbarHTML(key) : '';
  }
  function syncBatchbar(key) {
    var main = document.querySelector('.main-inner');
    if (main) {
      var existing = main.querySelector('.batchbar[data-batchbar="' + key + '"]');
      if (!ui.batchMode[key]) {
        if (existing) existing.remove();
      } else if (existing) {
        existing.outerHTML = batchbarHTML(key);
      } else {
        main.insertAdjacentHTML('beforeend', batchbarHTML(key));
      }
    }
    updateBatchBody();
  }
  function selectAllHeadHTML(key) {
    return '<label class="sel-head sel-box sel-all"><input type="checkbox" data-sel-all="' + key + '" aria-label="' + tr('select.m007') + '"></label>';
  }
  function batchHeadRowHTML(key, label) {
    return '<div class="batch-list-head"><label class="sel-box sel-all"><input type="checkbox" data-sel-all="' + key + '" aria-label="' + tr('select.m007') + '"></label><span>' + esc(label || tr('select.m007')) + '</span></div>';
  }
  function syncSelectAllState(key) {
    var map = selectionMap(key);
    var rows = selRows(key);
    var selected = 0;
    rows.forEach(function (row) { if (map[row.getAttribute('data-sel-id')]) selected++; });
    var all = rows.length > 0 && selected === rows.length;
    $$('[data-sel-all="' + key + '"]').forEach(function (cb) {
      cb.checked = all;
      cb.indeterminate = selected > 0 && !all;
      cb.disabled = rows.length === 0;
    });
  }
  function syncAllSelectAll() {
    Object.keys(ui.batchMode).forEach(syncSelectAllState);
  }
  function syncSelectionUI(key) {
    var map = selectionMap(key);
    selRows(key).forEach(function (row) {
      var id = row.getAttribute('data-sel-id');
      var on = !!map[id];
      row.classList.toggle('selected', on);
      if (key === 'pl' || key === 'lib' || key === 'orig') row.classList.toggle('pl-selected', on);
      row.setAttribute('aria-selected', on ? 'true' : 'false');
      var cb = row.querySelector('[data-sel-check]');
      if (cb) cb.checked = on;
    });
    syncSelectAllState(key);
    syncBatchbar(key);
  }
  function finishSelectionChange(key) {
    if (key === 'pl') syncPlSelection();
    else syncSelectionUI(key);
  }
  function setBatchMode(key, on) {
    Object.keys(ui.batchMode).forEach(function (other) {
      if (other === key) return;
      ui.batchMode[other] = false;
      var otherMap = selectionMap(other);
      Object.keys(otherMap).forEach(function (id) { delete otherMap[id]; });
      ui.selAnchor[other] = null;
    });
    if (key === 'pl' && window.Sortable && Sortable.utils) {
      $$('.pl-row').forEach(function (row) { Sortable.utils.deselect(row); });
    }
    ui.batchMode[key] = !!on;
    var map = selectionMap(key);
    Object.keys(map).forEach(function (id) { delete map[id]; });
    ui.selAnchor[key] = null;
    render();
  }
  function toggleBatch(key) {
    setBatchMode(key, !ui.batchMode[key]);
  }
  function selToggle(key, id, shift) {
    var map = selectionMap(key);
    var rows = selRows(key);
    var index = -1;
    for (var i = 0; i < rows.length; i++) {
      if (rows[i].getAttribute('data-sel-id') === String(id)) { index = i; break; }
    }
    if (index < 0) return;
    if (shift && ui.selAnchor[key] != null) {
      var anchor = -1;
      for (var j = 0; j < rows.length; j++) {
        if (rows[j].getAttribute('data-sel-id') === String(ui.selAnchor[key])) { anchor = j; break; }
      }
      if (anchor >= 0) {
        var from = Math.min(anchor, index);
        var to = Math.max(anchor, index);
        for (var k = from; k <= to; k++) {
          map[rows[k].getAttribute('data-sel-id')] = true;
        }
        finishSelectionChange(key);
        return;
      }
    }
    if (map[id]) delete map[id]; else map[id] = true;
    ui.selAnchor[key] = String(id);
    finishSelectionChange(key);
  }
  function selectAllBatch(key) {
    var map = selectionMap(key);
    if (key === 'pl') {
      applyPlSelection(selRows(key).map(function (row) { return Number(row.getAttribute('data-sel-id')); }), true);
      return;
    }
    selRows(key).forEach(function (row) { map[row.getAttribute('data-sel-id')] = true; });
    syncSelectionUI(key);
  }
  function invertBatch(key) {
    var map = selectionMap(key);
    if (key === 'pl') {
      selRows(key).forEach(function (row) {
        var id = row.getAttribute('data-sel-id');
        if (map[id]) delete map[id]; else map[id] = true;
      });
      syncPlSelection();
      return;
    }
    selRows(key).forEach(function (row) {
      var id = row.getAttribute('data-sel-id');
      if (map[id]) delete map[id]; else map[id] = true;
    });
    syncSelectionUI(key);
  }
  function clearBatch(key) {
    if (key === 'pl') {
      applyPlSelection([]);
      ui.selAnchor[key] = null;
      return;
    }
    var map = selectionMap(key);
    Object.keys(map).forEach(function (id) { delete map[id]; });
    ui.selAnchor[key] = null;
    syncSelectionUI(key);
  }
  function resetBatchState() {
    Object.keys(ui.batchMode).forEach(function (key) {
      ui.batchMode[key] = false;
      var map = selectionMap(key);
      Object.keys(map).forEach(function (id) { delete map[id]; });
      ui.selAnchor[key] = null;
    });
    updateBatchBody();
  }

  document.addEventListener('click', function (e) {
    if (e.target.closest('button, a, input, label, select, textarea')) return;
    var row = e.target.closest('[data-sel-key]');
    if (!row) return;
    var key = row.getAttribute('data-sel-key');
    if (key === 'pl' || !ui.batchMode[key]) return;
    e.preventDefault();
    selToggle(key, row.getAttribute('data-sel-id'), e.shiftKey);
  });
  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Escape' || document.querySelector('#veil-root .veil')) return;
    var key = Object.keys(ui.batchMode).filter(function (k) { return ui.batchMode[k]; })[0];
    if (key) setBatchMode(key, false);
  });

  function modalLayerHTML(inner, wide, opts) {
    var attrs = '';
    if (opts && opts.draft) attrs += ' data-locked="1" data-editable="1"';
    if (opts && opts.discard) attrs += ' data-discard-confirm="1"';
    if (opts && opts.editKey) attrs += ' data-edit-key="' + esc(opts.editKey) + '"';
    if (opts && opts.editKind) attrs += ' data-edit-kind="' + esc(opts.editKind) + '"';
    return '<div class="veil" data-veil><div class="modal' + (wide ? ' wide' : '') + '" role="dialog" aria-modal="true"' + attrs + '>' + inner + '</div></div>';
  }
  function modalControlSnapshot(modal) {
    var parts = [];
    $$('input, textarea, select', modal).forEach(function (el) {
      if (el.hasAttribute('data-page-size') || el.closest('.sel-box')) return;
      if (el.type === 'file') {
        parts.push(el.files ? Array.prototype.map.call(el.files, function (f) { return f.name + ':' + f.size + ':' + f.lastModified; }).join(',') : '');
      } else if (el.type === 'checkbox' || el.type === 'radio') {
        parts.push(el.checked ? '1' : '0');
      } else {
        parts.push(String(el.value == null ? '' : el.value));
      }
    });
    return parts.join('\u001f');
  }
  function modalSnapshot(modal) {
    var kind = modal.getAttribute('data-edit-kind');
    if (kind === 'bg') {
      var urlInput = $('#bg-url');
      return JSON.stringify({
        mode: ui.bgMode,
        draft: ui.bgDraft || '',
        url: urlInput ? String(urlInput.value || '').trim() : '',
        file: ui.bgFile ? [ui.bgFile.name, ui.bgFile.size, ui.bgFile.lastModified].join(':') : ''
      });
    }
    return modalControlSnapshot(modal);
  }
  function setModalBaseline(modal, retained) {
    if (!modal) return;
    if (!modal.hasAttribute('data-editable')) return;
    modal.setAttribute('data-edit-baseline', retained || modalSnapshot(modal));
  }
  function openModal(inner, wide, opts) {
    var root = $('#veil-root');
    var retained = '';
    if (opts && opts.editKey) {
      var prev = root.querySelector('.modal[data-edit-key="' + opts.editKey + '"]');
      if (prev) retained = prev.getAttribute('data-edit-baseline') || '';
    }
    ui.modalToken += 1;
    root.innerHTML = modalLayerHTML(inner, wide, opts);
    var modal = root.querySelector('.modal');
    setModalBaseline(modal, retained);
    var first = root.querySelector('.modal input, .modal button, .modal select');
    if (first) setTimeout(function () { first.focus(); }, 30);
  }
  function pushModal(inner, wide, opts) {
    ui.modalToken += 1;
    var root = $('#veil-root');
    var layers = $$('#veil-root .veil');
    var under = layers[layers.length - 1];
    if (under) {
      under.classList.add('stacked-under');
      under.setAttribute('inert', '');
    }
    root.insertAdjacentHTML('beforeend', modalLayerHTML(inner, wide, opts));
    var modals = $$('#veil-root .modal');
    var top = modals[modals.length - 1];
    setModalBaseline(top);
    var first = top && top.querySelector('input, button, select');
    if (first) setTimeout(function () { first.focus(); }, 30);
  }
  function activeModalLayers() {
    return $$('#veil-root .veil:not(.leaving)');
  }
  function modalContains(el) {
    var veil = el && el.closest ? el.closest('.veil') : null;
    return !!veil && activeModalLayers().indexOf(veil) !== -1;
  }
  function restoreModalStack() {
    var layers = activeModalLayers();
    if (!layers.length) { $('#veil-root').innerHTML = ''; return; }
    var top = layers[layers.length - 1];
    top.classList.remove('stacked-under');
    top.removeAttribute('inert');
  }
  function closeModal() {
    var layers = activeModalLayers();
    if (!layers.length) return;
    var veil = layers[layers.length - 1];
    var modal = veil.querySelector('.modal');
    var cb = modal && modal._tmrConfirmCb;
    var onClose = modal && modal._tmrOnClose;
    if (modal) {
      modal._tmrConfirmCb = null;
      modal._tmrOnClose = null;
    }
    if (onClose) onClose();
    if (modal && modal.getAttribute('data-edit-kind') === 'bg') {
      revokeBlobUrl(ui.bgDraft);
      ui.bgDraft = '';
    }
    $$('img', veil).forEach(function (img) { revokeBlobUrl(img.getAttribute('src')); });
    if (state.settings.motion === false) {
      veil.remove();
      restoreModalStack();
      if (cb) cb(false);
      return;
    }
    var token = ++ui.modalToken;
    veil.classList.add('leaving');
    setTimeout(function () {
      if (ui.modalToken !== token) return;
      if (veil.parentNode) veil.remove();
      restoreModalStack();
    }, 180);
    if (cb) cb(false);
  }
  function removeTopModalImmediate() {
    var layers = activeModalLayers();
    if (!layers.length) return;
    layers[layers.length - 1].remove();
    restoreModalStack();
  }
  function isModalDirty(modal) {
    if (!modal || !modal.hasAttribute('data-editable')) return false;
    var baseline = modal.getAttribute('data-edit-baseline');
    if (baseline == null) return false;
    return modalSnapshot(modal) !== baseline;
  }
  function focusReturnTarget() {
    var target = ui.modalReturnFocus;
    ui.modalReturnFocus = null;
    if (target && document.contains(target)) {
      setTimeout(function () { try { target.focus(); } catch (e) { /* 忽略 */ } }, 220);
    }
  }
  function closeDiscardConfirm() {
    closeModal();
    focusReturnTarget();
  }
  function pushDiscardConfirm() {
    var active = document.activeElement;
    ui.modalReturnFocus = active && active.closest && active.closest('.veil') ? active : null;
    pushModal(
      modalHead(tr('modal.unsavedTitle'), tr('modal.unsavedBody')) +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('modal.keepEditing') + '</button><button class="btn btn-danger" data-action="discard-confirm">' + tr('modal.discardChanges') + '</button></div>',
      false,
      { discard: true }
    );
  }
  function requestCloseModal() {
    var layers = activeModalLayers();
    if (!layers.length) return;
    var topModal = layers[layers.length - 1].querySelector('.modal');
    if (topModal && topModal._tmrConfirmCb) {
      closeModal();
      return;
    }
    var run = topModal && topModal._tmrUpload;
    if (run && run === ui.upload && !run.finished) {
      confirmBox(tr('import.m251'), tr('import.m252'), tr('import.m253'), true, function (ok) {
        if (ok) cancelUpload(run);
      });
      return;
    }
    var modal = topModal;
    if (!modal) { closeModal(); return; }
    if (modal.hasAttribute('data-discard-confirm')) {
      closeDiscardConfirm();
      return;
    }
    if (isModalDirty(modal)) {
      pushDiscardConfirm();
      return;
    }
    closeModal();
  }
  function modalHead(title, sub) {
    return '<div class="modal-head"><div><h3>' + esc(title) + '</h3>' + (sub ? '<p>' + esc(sub) + '</p>' : '') + '</div><button class="btn btn-icon" data-action="modal-close" aria-label="' + tr('modal.m001') + '">' + icon('x') + '</button></div>';
  }
  function confirmBox(title, desc, label, danger, cb) {
    var inner = modalHead(title, desc) +
      '<div class="modal-foot"><button class="btn" data-action="confirm-cancel">' + tr('modal.m002') + '</button><button class="btn ' + (danger ? 'btn-danger' : 'btn-primary') + '" data-action="confirm-ok">' + esc(label) + '</button></div>';
    if (activeModalLayers().length) pushModal(inner, false, { confirm: true });
    else openModal(inner);
    var layers = activeModalLayers();
    var modal = layers.length ? layers[layers.length - 1].querySelector('.modal') : null;
    if (modal) {
      var close = modal.querySelector('.modal-head [data-action="modal-close"]');
      if (close) close.setAttribute('data-action', 'confirm-cancel');
      modal._tmrConfirmCb = cb;
    }
  }

  /* ---------- 外观与字体 ---------- */

  function currentScheme() {
    var m = state.settings.appearance.mode;
    if (m === 'system') {
      try { return window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark'; } catch (e) { return 'dark'; }
    }
    return m === 'light' ? 'light' : 'dark';
  }

  function applyDockVars() {
    var d = state.settings.dock;
    var root = document.documentElement.style;
    root.setProperty('--dock-active-bg', 'rgba(10,12,18,' + d.active.bgAlpha + ')');
    root.setProperty('--dock-active-alpha', String(d.active.alpha));
    root.setProperty('--dock-active-scale', String(d.active.scale));
    root.setProperty('--dock-hidden-bg', 'rgba(10,12,18,' + d.hidden.bgAlpha + ')');
    root.setProperty('--dock-hidden-alpha', String(d.hidden.alpha));
    root.setProperty('--dock-hidden-scale', String(d.hidden.scale));
    root.setProperty('--dock-hidden-offset', d.hidden.offsetY + 'px');
  }

  function fontFormat(url) {
    if (/\.woff2($|\?)/i.test(url)) return ' format("woff2")';
    if (/\.woff($|\?)/i.test(url)) return ' format("woff")';
    if (/\.otf($|\?)/i.test(url)) return ' format("opentype")';
    if (/\.ttf($|\?)/i.test(url)) return ' format("truetype")';
    return '';
  }

  function applyFont() {
    var f = state.settings.appearance.font;
    var style = $('#app-font');
    if (!style) {
      style = document.createElement('style');
      style.id = 'app-font';
      document.head.appendChild(style);
    }
    var family = (f.family || '').trim();
    var link = $('#app-font-link');

    if (f.source === 'system') {
      if (link) link.remove();
      style.textContent = '';
      document.documentElement.style.setProperty('--font-family', SYSTEM_FONT_STACK);
      ui.fontStatus = '';
      updateFontStatus();
      return;
    }

    if (f.source === 'local' && f.dataUrl) {
      if (link) link.remove();
      style.textContent = '@font-face{font-family:"' + cssString(family) + '";src:' + cssUrl(f.url || f.dataUrl) + ';font-display:swap;}';
    } else if ((f.source === 'url' || f.source === 'mirror') && f.url) {
      if (/\.css($|\?)/i.test(f.url)) {
        style.textContent = '';
        if (!link) {
          link = document.createElement('link');
          link.id = 'app-font-link';
          link.rel = 'stylesheet';
          document.head.appendChild(link);
        }
        link.href = f.url;
      } else {
        if (link) link.remove();
        style.textContent = '@font-face{font-family:"' + cssString(family) + '";src:' + cssUrl(f.url) + fontFormat(f.url) + ';font-display:swap;}';
      }
    } else {
      if (link) link.remove();
      style.textContent = '';
    }

    var stack = family ? '"' + cssString(family) + '", ' : '';
    document.documentElement.style.setProperty('--font-family', stack + 'ui-sans-serif, -apple-system, "Segoe UI", "Noto Sans SC", "PingFang SC", "Microsoft YaHei", sans-serif');

    if (!family) { ui.fontStatus = ''; updateFontStatus(); return; }
    var token = ++ui.fontToken;
    ui.fontStatus = 'loading';
    updateFontStatus();
    if (document.fonts && document.fonts.load) {
      document.fonts.load('16px "' + family.replace(/"/g, '') + '"').then(function () {
        if (token !== ui.fontToken) return;
        ui.fontStatus = 'ok';
        updateFontStatus();
      }).catch(function () {
        if (token !== ui.fontToken) return;
        ui.fontStatus = 'fail';
        document.documentElement.style.setProperty('--font-family', 'ui-sans-serif, -apple-system, "Segoe UI", "Noto Sans SC", "PingFang SC", "Microsoft YaHei", sans-serif');
        updateFontStatus();
      });
    }
  }

  function updateFontStatus() {
    var el = $('#font-status');
    if (!el) return;
    var map = {
      ok: [tr('appearance.m001'), 'ok'],
      fail: [tr('appearance.m002'), 'fail'],
      loading: [tr('appearance.m003') + ' 20MB', ''],
      '': [tr('appearance.m004'), '']
    };
    var v = map[ui.fontStatus] || map[''];
    el.className = 'font-status ' + v[1];
    el.textContent = v[0];
  }

  function applyFavicon() {
    var f = (state.settings.appearance && state.settings.appearance.favicon) || {};
    $$('link[data-tmr-icon]').forEach(function (el) { el.remove(); });
    var def = $('#default-favicon');
    var any = false;
    [['64x64', f.icon64], ['128x128', f.icon128], ['300x300', f.icon300]].forEach(function (slot) {
      if (!slot[1]) return;
      any = true;
      var link = document.createElement('link');
      link.rel = 'icon';
      link.sizes = slot[0];
      link.type = /\.ico($|\?)/i.test(slot[1]) ? 'image/x-icon' : 'image/png';
      link.href = slot[1];
      link.setAttribute('data-tmr-icon', '1');
      document.head.appendChild(link);
    });
    if (def) {
      if (any) def.removeAttribute('rel');
      else def.setAttribute('rel', 'icon');
    }
  }

  function applyAppearance() {
    var scheme = currentScheme();
    document.documentElement.dataset.theme = scheme;
    document.documentElement.dataset.motion = state.settings.motion === false ? 'off' : 'on';
    var lang = state.settings.language || DEFAULT_LANG;
    if (window.TMR_I18N) window.TMR_I18N.setLang(lang);
    var a = state.settings.appearance[scheme] || state.settings.appearance.dark;
    var accent = a.accent || '#ffb46b';
    document.documentElement.style.setProperty('--accent', accent);
    document.documentElement.style.setProperty('--accent-text', readableInk(accent));
    document.documentElement.style.setProperty('--play-bg', a.playBg ? cssUrl(a.playBg) : 'url("assets/bg.webp")');
    document.documentElement.style.setProperty('--admin-bg', a.adminBg ? cssUrl(a.adminBg) : 'none');
    applyDockVars();
    applyFont();
    applyFavicon();
    document.title = state.brand || DEFAULT_BRAND;
  }

  /* ---------- 播放状态 ---------- */

  function currentTrack() { return state.current.trackId ? trackById(state.current.trackId) : null; }
  function currentDuration() {
    var t = currentTrack();
    if (t) return t.duration;
    return (Number(state.current.durationMs) || 0) / 1000;
  }
  function elapsedSec() {
    if (!state.current.trackId) return 0;
    var base = Number(state.current.offsetSec) || 0;
    if (state.current.playing && state.current.startedAt) {
      base += (Date.now() - state.current.startedAt) / 1000 * SPEED;
    }
    return Math.min(currentDuration(), Math.max(0, base));
  }
  function setElapsed(sec) {
    state.current.offsetSec = Math.max(0, Math.min(currentDuration(), sec));
    state.current.startedAt = Date.now();
  }

  function emptyCurrent() {
    return { playing: false, startedAt: 0, trackId: null, title: '', artist: '', album: '', offsetSec: 0 };
  }

  function advance() {
    var cur = state.current;
    if (cur.trackId) {
      state.queue.push({ trackId: cur.trackId, title: cur.title || '', artist: cur.artist || '', album: cur.album || '' });
      state.history.unshift({ trackId: cur.trackId, at: Date.now() });
      if (state.history.length > 200) state.history.length = 200;
      state.playCount += 1;
    }
    if (state.settings.autoShuffle && state.queue.length > 1 && state.playCount >= state.queue.length) {
      shuffleArray(state.queue);
      state.playCount = 0;
    }
    var next = state.queue.shift();
    if (next) {
      state.current = { playing: true, startedAt: Date.now(), trackId: next.trackId, title: next.title || '', artist: next.artist || '', album: next.album || '', offsetSec: 0 };
    } else {
      state.current = emptyCurrent();
    }
    save();
  }

  function shuffleArray(arr) {
    for (var i = arr.length - 1; i > 0; i--) {
      var j = Math.floor(Math.random() * (i + 1));
      var tmp = arr[i]; arr[i] = arr[j]; arr[j] = tmp;
    }
  }

  function autoShuffleLabel() {
    if (!state.settings.autoShuffle) return tr('queue.m014');
    var cycle = Number(state.settings.shuffleAfter) > 0
      ? Number(state.settings.shuffleAfter)
      : state.queue.length + (state.current && state.current.trackId ? 1 : 0);
    return tr('queue.m056', { count: Math.max(1, cycle - (Number(state.playCount) || 0)) });
  }

  function beginPlay() {
    if (state.current.trackId) {
      if (!state.current.playing) resumePlayback();
      return;
    }
    var next = state.queue.shift();
    if (!next) { toast(tr('playback.m001')); return; }
    state.current = { playing: true, startedAt: Date.now(), trackId: next.trackId, title: next.title || '', artist: next.artist || '', album: next.album || '', offsetSec: 0 };
    state.playCount = 0;
    state.streamStartedAt = Date.now();
    if (state.settings.cacheMode === 'immediate') {
      state.cacheReadyAt = Date.now();
      state.playMode = 'cache';
      fastForwardMedia(cacheTotalSec());
      toast(tr('playback.m002') + ' ' + cacheTotalSec() + ' ' + tr('playback.m003'));
    } else {
      state.cacheReadyAt = Date.now() + cacheTotalSec() / SPEED * 1000;
      state.playMode = 'live';
    }
    save();
    render();
  }

  function pausePlayback() {
    if (!state.current.trackId || !state.current.playing) return;
    state.current.offsetSec = elapsedSec();
    state.current.startedAt = 0;
    state.current.playing = false;
    save();
    render();
  }

  function resumePlayback() {
    if (!state.current.trackId) { beginPlay(); return; }
    if (state.current.playing) return;
    if (elapsedSec() >= currentDuration()) {
      advance();
      render();
      return;
    }
    state.current.playing = true;
    state.current.startedAt = Date.now();
    save();
    render();
  }

  function fastForwardMedia(sec) {
    var remain = Math.max(0, Number(sec) || 0);
    var guard = 0;
    while (remain > 0.001 && guard++ < 1000) {
      if (!state.current.trackId) {
        var head = state.queue.shift();
        if (!head) { state.current = emptyCurrent(); break; }
        state.current = { playing: true, startedAt: Date.now(), trackId: head.trackId, title: head.title || '', artist: head.artist || '', album: head.album || '', offsetSec: 0 };
        continue;
      }
      var left = currentDuration() - elapsedSec();
      if (remain < left) {
        setElapsed(elapsedSec() + remain);
        remain = 0;
        break;
      }
      remain -= left;
      var cur = state.current;
      state.queue.push({ trackId: cur.trackId, title: cur.title || '', artist: cur.artist || '', album: cur.album || '' });
      var next = state.queue.shift();
      if (!next) { state.current = emptyCurrent(); break; }
      state.current = { playing: true, startedAt: Date.now(), trackId: next.trackId, title: next.title || '', artist: next.artist || '', album: next.album || '', offsetSec: 0 };
    }
    state.playCount = 0;
    save();
  }






  /* ---------- 路由 ---------- */

  function routeName() {
    var p = location.pathname || '/';
    if (p === '/' || p === '' || p === '/play' || p === '/play/') return 'play';
    if (p === '/admin' || p === '/admin/') return 'admin/queue';
    if (p.indexOf('/admin/') === 0) {
      var sub = p.slice('/admin/'.length).replace(/\/+$/, '');
      return 'admin/' + (sub || 'queue');
    }
    return 'play';
  }
  function routePath(target) {
    var value = String(target || '').trim();
    if (!value) return '/';
    if (value.charAt(0) === '#') {
      value = value.replace(/^#\/?/, '');
      return routePath(value || 'play');
    }
    if (value.charAt(0) === '/') {
      if (value === '/play' || value === '/play/') return '/';
      if (value === '/') return '/';
      if (value === '/admin' || value === '/admin/') return '/admin/queue';
      if (value.indexOf('/admin/') === 0) return value;
      return '/';
    }
    if (value === 'play') return '/';
    if (value === 'admin' || value === 'admin/') return '/admin/queue';
    if (value.indexOf('admin/') === 0) return '/' + value;
    return '/' + value;
  }
  function setRouteLoading(on) {
    var el = document.getElementById('route-progress');
    var app = $('#app');
    if (on) {
      if (!el) {
        el = document.createElement('div');
        el.id = 'route-progress';
        el.setAttribute('role', 'progressbar');
        el.setAttribute('aria-label', tr('app.m003'));
        document.body.appendChild(el);
      }
      el.classList.add('show');
      if (app) app.setAttribute('aria-busy', 'true');
      return;
    }
    if (el) el.classList.remove('show');
    if (app) app.removeAttribute('aria-busy');
  }
  function setButtonBusy(btn, busy, label) {
    if (!btn) return;
    if (busy) {
      if (btn.disabled) return;
      btn.setAttribute('data-busy-label', btn.textContent || '');
      btn.disabled = true;
      btn.classList.add('is-loading');
      if (label) btn.textContent = label;
      return;
    }
    btn.disabled = false;
    btn.classList.remove('is-loading');
    if (btn.hasAttribute('data-busy-label')) {
      btn.textContent = btn.getAttribute('data-busy-label');
      btn.removeAttribute('data-busy-label');
    }
  }
  function navigate(target) {
    var next = routePath(target);
    if (location.pathname === next && !location.search) { renderNav(); return; }
    try {
      history.pushState(null, '', next);
    } catch (e) {
      location.href = next;
      return;
    }
    closeModal();
    toggleDrawer(false);
    wakePlay();
    renderNav();
  }
  function migrateLegacyRoute() {
    if (!location.hash || location.hash.indexOf('#/') !== 0) return;
    var legacy = location.hash.replace(/^#\/?/, '');
    var next = routePath(legacy || 'play');
    try { history.replaceState(null, '', next); } catch (e) { /* 忽略 */ }
  }
  async function prepareRoute(r) {
    if (!state.booted || !state.admin.setup) return;
    if (r === 'play') {
      await pingPlay();
      return;
    }
    if (r.indexOf('admin') !== 0 || !state.loggedIn) return;
    if (r === 'admin/queue') {
      await Promise.all([refreshStatus(), refreshTracks()]);
      return;
    }
    if (r === 'admin/library') {
      await Promise.all([refreshDirs(), refreshTracks()]);
      return;
    }
    if (r === 'admin/playlists') {
      await Promise.all([refreshPlaylists(), refreshTracks()]);
      return;
    }
    if (r === 'admin/import') {
      await Promise.all([refreshDirs(), refreshJobs(), refreshIncomingFiles()]);
      return;
    }
    if (r === 'admin/storage') {
      await Promise.all([refreshSettingsOnly(), refreshTransfers(), refreshCleanup().catch(function () {})]);
      await refreshTracks();
      return;
    }
    if (r === 'admin/settings') {
      await refreshSettingsOnly();
      if (ui.settingsTab === 'account') await refreshListeners();
    }
  }

  async function renderNav() {
    resetBatchState();
    var r = routeName();
    var prev = ui.route || '';
    ui.route = r;
    if (prev === 'play' && r !== 'play') teardownPlayer();
    if (r === 'play') {
      player.mode = storedPlayerMode();
      state.playMode = player.mode;
      playTabEnter();
    }
    var seq = ++ui.routeSeq;
    setRouteLoading(true);
    try {
      await prepareRoute(r);
    } catch (e) {
      if (seq !== ui.routeSeq) return;
      setRouteLoading(false);
      if (e.status === 401) {
        state.loggedIn = false;
        navigate('/admin/login');
        return;
      }
      notifyError(e);
    }
    if (seq !== ui.routeSeq) return;
    setRouteLoading(false);
    if (state.settings.motion !== false && typeof document.startViewTransition === 'function') {
      try {
        document.startViewTransition(function () { render(); });
        return;
      } catch (e) { /* 回退普通渲染 */ }
    }
    render();
  }
  function render() {
    if (!state.booted) return;
    var r = routeName();
    if (!state.admin.setup) {
      if (r !== 'admin/setup') { navigate('/admin/setup'); return; }
      renderSetup();
      return;
    }
    if (r === 'play' || r === '') { renderPlay(); return; }
    if (r === 'admin/setup') { renderSetup(); return; }
    if (r === 'admin/login') { renderLogin(); return; }
    if (r.indexOf('admin') === 0) {
      if (!state.admin.setup) { navigate('/admin/setup'); return; }
      if (!state.loggedIn) { navigate('/admin/login'); return; }
      renderAdmin(r.replace(/^admin\/?/, '') || 'queue');
      return;
    }
    renderPlay();
  }

  /* ---------- 播放页 ---------- */

  function nowDisplay() {
    var m = playMeta();
    if (!m) return { title: tr('play.m001'), artist: '' };
    return { title: m.title, artist: m.artist };
  }

  function renderTopText() {
    var order = state.settings.displayOrder;
    if (!playMeta()) {
      return '<span class="np-title">' + tr('play.m002') + '</span><span class="np-sub">' + tr('play.m003') + '</span>';
    }
    var m = nowDisplay();
    if (order === 'title-only') {
      return '<span class="np-line">' + esc(m.title) + '</span>';
    }
    if (order === 'artist-title') {
      return '<span class="np-line">' + esc((m.artist ? m.artist + ' - ' : '') + m.title) + '</span>';
    }
    if (order === 'title-artist') {
      return '<span class="np-line">' + esc(m.title + (m.artist ? ' - ' + m.artist : '')) + '</span>';
    }
    return '<span class="np-title">' + esc(m.title) + '</span><span class="np-sub">' + esc(m.artist) + '</span>';
  }

  function updatePlayTop() {
    var top = $('.play-top');
    if (top) top.innerHTML = renderTopText();
  }

  function updatePlayState() {
    if (routeName() !== 'play') return;
    var el = $('[data-play-state]');
    if (!el) return;
    var msg = '';
    var cls = '';
    if (cacheClear.deadline) {
      var clearSec = Math.max(0, Math.ceil((cacheClear.deadline - Date.now()) / 1000));
      msg = tr('play.m077', { sec: clearSec });
      cls = ' warn';
    } else if (player.mode === 'cache' && player.wantPlay && (player.conn === 'offline' || player.stalledSince)) {
      var buffered = cacheBufferedAhead();
      var ahead = Math.ceil(buffered);
      var local = localCache.enabled ? cacheStoredRemainingSec() : 0;
      if (buffered > 0.5 && local > 0) {
        msg = tr('play.m078', { sec: Math.max(local, ahead) });
        cls = ' warn';
      } else if (buffered > 0.5) {
        msg = tr('play.m057', { sec: ahead });
        cls = ' warn';
      } else {
        msg = tr('play.m058');
        cls = ' crit';
      }
    }
    el.hidden = !msg;
    el.textContent = msg;
    el.className = 'play-state' + cls;
  }

  function renderPlay() {
    playTabEnter();
    var playing = !!player.playing;
    var dock = state.settings.dock;
    var adminDock = state.settings.showAdmin ? '<a class="dock-btn" href="/admin/queue" aria-label="' + tr('play.m014') + '" title="' + tr('play.m015') + '">' + icon('user') + '</a>' : '';
    $('#app').innerHTML =
      '<div class="play' + (ui.idleHidden ? ' idle' : '') + '" data-play>' +
      '<a class="brand-mini" href="/">' + esc(state.brand) + '</a>' +
      '<header class="play-top">' + renderTopText() + '</header>' +
      '<div class="play-state" data-play-state role="status" aria-live="polite" hidden></div>' +
      '<button class="online-globe" data-action="globe-info" aria-label="' + tr('play.m004') + '">' + icon('globe') + '<b>' + (state.listenersCount || 0) + '</b></button>' +
      '<main class="play-center">' +
      '<button class="play-btn' + (playing ? ' stop' : '') + '" data-action="toggle-play" aria-label="' + (playing ? tr('play.m005') : tr('play.m006')) + '">' + icon(playing ? 'pause' : 'play') + '</button>' +
      '</main>' +
      '<div class="dock-wrap' + (dock.alwaysActive ? ' always' : '') + '" data-dock>' +
      '<nav class="play-dock" aria-label="' + tr('play.m007') + '">' +
      '<button class="dock-btn" data-action="open-history" aria-label="' + tr('play.m008') + '" title="' + tr('play.m009') + '">' + icon('history') + '</button>' +
      '<button class="dock-btn" data-action="toggle-volume" aria-label="' + tr('player.volume') + '" title="' + tr('player.volume') + '">' + icon('volume') + '</button>' +
      '<button class="dock-btn" data-action="open-listen-settings" aria-label="' + tr('play.m010') + '" title="' + tr('play.m011') + '">' + icon('settings') + '</button>' +
      '<button class="dock-btn" data-action="open-about" aria-label="' + tr('play.m012') + '" title="' + tr('play.m013') + '">' + icon('help') + '</button>' +
      adminDock +
      '</nav></div>' +
      '<div class="volume-pop' + (ui.volumeOpen ? ' open' : '') + '" data-volume-pop>' +
      '<div class="volume-head"><b>' + tr('player.volume') + '</b><span data-volume-val>' + player.volumePercent + '%</span></div>' +
      '<input type="range" min="0" max="' + (player.volumeBlocked ? 100 : 200) + '" step="5" value="' + player.volumePercent + '" data-volume-range aria-label="' + tr('player.volume') + '">' +
      '<div class="volume-actions"><button class="btn btn-sm" data-action="volume-reset">' + tr('player.volumeReset') + '</button></div>' +
      '<p class="hint volume-note" data-volume-note' + (player.volumeBlocked ? '' : ' style="display:none"') + '>' + tr('player.volumeUnsupported') + '</p>' +
      '</div>' +
      '</div>';
    bindDock();
    ui.metaMode = player.mode;
    updatePlayState();
    updateVolumeUI();
  }

  function bindDock() {
    var wrap = $('[data-dock]');
    if (!wrap) return;
    var activate = function () {
      ui.dockActive = true;
      wrap.classList.add('active');
    };
    wrap.addEventListener('pointerenter', activate);
    wrap.addEventListener('pointerleave', function () {
      if (state.settings.dock.alwaysActive) return;
      ui.dockActive = false;
      wrap.classList.remove('active');
    });
    wrap.addEventListener('touchstart', function () { activate(); }, { passive: true });
    var play = $('[data-play]');
    if (play) {
      play.addEventListener('click', function (e) {
        if (e.target.closest('[data-dock]') || state.settings.dock.alwaysActive) return;
        ui.dockActive = false;
        wrap.classList.remove('active');
      });
    }
  }

  function idleThreshold() {
    return clampNum(state.settings.idleWakePx, 100, 2000, 500);
  }

  function resetWakeTravel() {
    ui.wakeTravel = 0;
    ui.lastPointerX = null;
    ui.lastPointerY = null;
  }

  function armIdleTimer() {
    clearTimeout(ui.idleTimer);
    if (routeName() !== 'play') return;
    ui.idleTimer = setTimeout(function () {
      if (routeName() !== 'play') return;
      ui.idleHidden = true;
      resetWakeTravel();
      var p = $('.play');
      if (p) p.classList.add('idle');
    }, IDLE_MS);
  }

  function wakePlay() {
    ui.idleHidden = false;
    var play = $('.play');
    if (play) play.classList.remove('idle');
    resetWakeTravel();
    armIdleTimer();
  }

  function suppressNextClick() {
    ui.suppressClick = true;
    clearTimeout(ui.suppressTimer);
    ui.suppressTimer = setTimeout(function () { ui.suppressClick = false; }, 900);
  }

  function onIdlePointerDown() {
    if (ui.idleHidden) suppressNextClick();
    wakePlay();
  }

  function onIdlePointerMove(e) {
    if (routeName() !== 'play') return;
    if (!ui.idleHidden) {
      resetWakeTravel();
      armIdleTimer();
      return;
    }
    if (ui.lastPointerX == null || ui.lastPointerY == null) {
      ui.lastPointerX = e.clientX;
      ui.lastPointerY = e.clientY;
      return;
    }
    var dx = e.clientX - ui.lastPointerX;
    var dy = e.clientY - ui.lastPointerY;
    ui.lastPointerX = e.clientX;
    ui.lastPointerY = e.clientY;
    ui.wakeTravel += Math.sqrt(dx * dx + dy * dy);
    if (ui.wakeTravel >= idleThreshold()) wakePlay();
  }

  function onIdleKeyDown(e) {
    if (ui.idleHidden) {
      var target = e.target;
      if (target && target.closest && target.closest('button,a,input,select,textarea,[data-action]')) {
        e.preventDefault();
        if (target.blur) target.blur();
      }
    }
    wakePlay();
  }

  function bindPlayIdle() {
    document.addEventListener('pointerdown', onIdlePointerDown, { passive: true });
    document.addEventListener('pointermove', onIdlePointerMove, { passive: true });
    document.addEventListener('keydown', onIdleKeyDown, { passive: false });
    document.addEventListener('touchstart', onIdlePointerDown, { passive: true });
    document.addEventListener('click', function (e) {
      if (!ui.suppressClick) return;
      ui.suppressClick = false;
      clearTimeout(ui.suppressTimer);
      e.preventDefault();
      e.stopPropagation();
    }, true);
    wakePlay();
  }

  function globeInfo() {
    toast(tr('play.m050', { n: state.listenersCount || 0 }));
  }

  function togglePlay() {
    if (player.playing) pauseAudio();
    else startAudio();
  }

  async function playStart() {
    if (state.settings.playPasswordOn && !player.unlocked) {
      passwordPrompt();
      return;
    }
    await startAudio();
  }

  async function unlockPlay() {
    var input = $('#pp');
    if (!input) return;
    try {
      await api('/api/listen/auth', { method: 'POST', body: { password: input.value } });
      player.unlocked = true;
      await pingPlay();
      var next = unlockAfterAuth;
      unlockAfterAuth = null;
      closeModal();
      if (next) {
        await next();
        return;
      }
      await startAudio();
    } catch (e) {
      var err = $('#pp-err');
      if (err) err.textContent = errorText(e) || tr('play.m055');
    }
  }

  async function openHistory() {
    var items = [];
    try {
      var data = await api('/api/history');
      items = data.history || [];
    } catch (e) {
      if (e.status === 401 && state.settings.playPasswordOn) {
        player.unlocked = false;
        passwordPrompt(openHistory);
        return;
      }
      notifyError(e);
      return;
    }
    ui.historyItems = items;
    resetPage('history');
    renderHistoryModal();
  }

  function renderHistoryModal() {
    var items = ui.historyItems || [];
    var paged = pageData('history', items);
    var rows = paged.items.map(function (h, local) {
      var i = paged.info.start + local;
      return '<div class="history-row"><span class="idx">' + (i + 1) + '</span><span class="t-title"><b>' + esc(h.title) + '</b><span>' + esc(h.artist) + '</span></span><span class="at">' + fmtClock(h.startedAt) + '</span></div>';
    }).join('');
    openModal(
      modalHead(tr('play.m025'), tr('play.m052') + ' 200 ' + tr('play.m027')) +
      '<div class="modal-body"><div class="history-list">' + (rows || '<div class="empty">' + tr('play.m028') + '</div>') + '</div>' + pagerHTML('history', items.length) + '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('play.m029') + '</button></div>'
    );
  }

  function cacheHint() {
    var total = cacheTotalSec();
    if (state.settings.cacheMode === 'immediate') return tr('play.m030');
    if (!state.current || !state.current.trackId) return tr('play.cachePrepare', { sec: total });
    if (cacheIsReady()) return state.settings.cacheMode === 'immediate' ? tr('play.m030') : tr('play.m031');
    return tr('play.m032') + ' ' + cacheRemainingSec() + ' ' + tr('play.m033') + ' ' + total + ' ' + tr('play.m034');
  }

  function localCacheBytesLabel() {
    var bytes = Number(localCache.stats.bytes) || 0;
    if (bytes >= 1048576) return (bytes / 1048576).toFixed(1) + ' MB';
    if (bytes >= 1024) return (bytes / 1024).toFixed(0) + ' KB';
    return bytes + ' B';
  }

  function localCacheUsageRow() {
    var stored = Number(localCache.stats.stored) || 0;
    return '<div class="set-field"><div class="info"><b>' + tr('play.m068') + '</b><span id="local-cache-usage">' + localCacheBytesLabel() + commaSep() + stored + ' ' + tr('play.m069') + '</span></div></div>';
  }

  function localCacheSettingsHTML(mode) {
    if (mode === 'live') return localCacheUsageRow();
    var supported = !!localCache.supported;
    var off = !localCache.enabled || !supported;
    var disabled = supported ? '' : ' disabled';
    var stored = Number(localCache.stats.stored) || 0;
    var hint = !supported ? tr('play.m080') : (off ? tr('play.m079') : tr('play.m071') + (localCache.stats.degraded ? ' ' + tr('play.m072') : ''));
    var memory = localCache.enabled && supported ?
      '<div class="field"><label for="local-cache-memory">' + tr('play.m065') + '</label><div class="range-row"><input id="local-cache-memory" type="range" min="30" max="60" step="15" value="' + localCache.memorySeconds + '"><span class="range-val" id="local-cache-memory-val">' + localCache.memorySeconds + ' ' + tr('play.m066') + '</span></div><span class="hint">' + tr('play.m067') + '</span></div>' : '';
    return '<div class="set-block"><h3>' + icon('radio') + tr('play.m062') + '</h3>' +
      '<div class="set-field"><div class="info"><b>' + tr('play.m063') + '</b><span>' + tr('play.m064') + '</span></div><label class="switch"><input id="local-cache-off" type="checkbox"' + (off ? ' checked' : '') + disabled + '><span class="track"></span></label></div>' +
      memory +
      '<div class="set-field"><div class="info"><b>' + tr('play.m068') + '</b><span id="local-cache-usage">' + localCacheBytesLabel() + commaSep() + stored + ' ' + tr('play.m069') + '</span></div><button class="btn btn-sm btn-danger" id="local-cache-clear" data-action="local-cache-clear"' + (stored ? '' : ' disabled') + '>' + icon('trash') + tr('play.m070') + '</button></div>' +
      '<p class="hint">' + esc(hint) + '</p></div>';
  }

  function updateLocalCacheUI() {
    var sw = $('#local-cache-off');
    if (sw) {
      sw.checked = !localCache.enabled || !localCache.supported;
      sw.disabled = !localCache.supported;
    }
    var mem = $('#local-cache-memory');
    if (mem) {
      mem.value = String(localCache.memorySeconds);
      mem.disabled = !localCache.enabled || !localCache.supported;
    }
    var memVal = $('#local-cache-memory-val');
    if (memVal) memVal.textContent = localCache.memorySeconds + ' ' + tr('play.m066');
    var usage = $('#local-cache-usage');
    if (usage) {
      var stored = Number(localCache.stats.stored) || 0;
      usage.textContent = localCacheBytesLabel() + commaSep() + stored + ' ' + tr('play.m069');
    }
    var clear = $('#local-cache-clear');
    if (clear) clear.disabled = !(Number(localCache.stats.stored) > 0);
  }

  function listenSettingsInner() {
    var mode = player.mode || 'live';
    var ready = cacheIsReady();
    var cacheFields = mode === 'cache' ?
      '<div class="field"><label>' + tr('play.m041') + '</label><p class="hint">' + state.settings.cacheSeconds + ' ' + tr('play.m042') + '</p></div>' +
      localCacheSettingsHTML('cache') :
      localCacheSettingsHTML('live');
    return modalHead(tr('play.m035'), tr('play.m036') + ' 8 ' + tr('play.m037')) +
      '<div class="modal-body">' +
      '<div class="field"><label>' + tr('play.m038') + '</label><div class="seg">' +
      '<button class="seg-btn' + (mode === 'live' ? ' active' : '') + '" data-action="listen-mode" data-mode="live">' + tr('play.m039') + '</button>' +
      '<button id="cache-mode-btn" class="seg-btn' + (mode === 'cache' ? ' active' : '') + '" data-action="listen-mode" data-mode="cache"' + (ready ? '' : ' disabled') + '>' + tr('play.m040') + '</button>' +
      '</div><p class="hint" id="cache-status">' + esc(cacheHint()) + '</p></div>' +
      cacheFields +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('play.m043') + '</button></div>';
  }

  function openListenSettings() {
    openModal(listenSettingsInner(), true);
  }

  function refreshListenSettings() {
    var modals = $$('#veil-root .modal');
    var modal = modals[modals.length - 1];
    if (!modal) return;
    var top = modal.scrollTop;
    modal.innerHTML = listenSettingsInner();
    modal.scrollTop = top;
  }

  async function setListenMode(mode) {
    if (mode === 'cache' && !cacheIsReady()) {
      toast(tr('play.m044'));
      return;
    }
    var wasActive = !!(player.playing || player.loading || player.wantPlay);
    player.startSeq += 1;
    player.loading = false;
    resetCacheRetry();
    if (wasActive) {
      destroyPlayer();
      cancelCacheClear();
    }
    player.mode = mode === 'cache' ? 'cache' : 'live';
    state.playMode = player.mode;
    try { localStorage.setItem(PLAYER_MODE_KEY, player.mode); } catch (e) {}
    try { await clearLocalCache(player.mode === 'cache' ? 'mode-cache' : 'mode-live'); } catch (e) { /* 忽略 */ }
    if (playOwner.held) playOwnerWrite();
    updateMediaSession();
    updatePlayTop();
    refreshListenSettings();
    toast(player.mode === 'cache' ? tr('play.m045') + ' ' + state.settings.cacheSeconds + ' ' + tr('play.m046') : tr('play.m047'));
    if (wasActive) startAudio();
    pingPlay();
  }

  function inlineMd(s) {
    s = esc(s);
    s = s.replace(/`([^`]+)`/g, '<code>$1</code>');
    s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
    s = s.replace(/\*([^*]+)\*/g, '<em>$1</em>');
    s = s.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2" target="_blank" rel="noopener">$1</a>');
    return s;
  }

  function renderMarkdown(md) {
    var lines = String(md || '').split(/\r?\n/);
    var out = [];
    var list = null;
    function closeList() { if (list) { out.push('</' + list + '>'); list = null; } }
    lines.forEach(function (line) {
      var t = line.trim();
      if (!t) { closeList(); return; }
      var m;
      if ((m = t.match(/^(#{1,3})\s+(.*)$/))) {
        closeList();
        var lv = m[1].length;
        out.push('<h' + lv + '>' + inlineMd(m[2]) + '</h' + lv + '>');
        return;
      }
      if ((m = t.match(/^[-*]\s+(.*)$/))) {
        if (list !== 'ul') { closeList(); out.push('<ul>'); list = 'ul'; }
        out.push('<li>' + inlineMd(m[1]) + '</li>');
        return;
      }
      if ((m = t.match(/^\d+\.\s+(.*)$/))) {
        if (list !== 'ol') { closeList(); out.push('<ol>'); list = 'ol'; }
        out.push('<li>' + inlineMd(m[1]) + '</li>');
        return;
      }
      if ((m = t.match(/^>\s+(.*)$/))) {
        closeList();
        out.push('<blockquote>' + inlineMd(m[1]) + '</blockquote>');
        return;
      }
      closeList();
      out.push('<p>' + inlineMd(t) + '</p>');
    });
    closeList();
    return out.join('');
  }

  function openAbout() {
    openModal(
      modalHead(tr('play.m048')) +
      '<div class="modal-body"><div class="md">' + renderMarkdown(state.settings.aboutMarkdown) + '</div></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('play.m049') + '</button></div>',
      true
    );
  }

  /* ---------- 认证 ---------- */

  function authShell(title, sub, body, foot, opts) {
    opts = opts || {};
    return '<div class="auth"><div class="auth-card card">' +
      (opts.hideBrand ? '' : '<div class="auth-brand">' + esc(state.brand) + '</div>') +
      '<h1>' + title + '</h1><p class="sub">' + sub + '</p>' +
      body + foot +
      '</div></div>';
  }

  function setupSteps(step) {
    return '<div class="wizard-steps">' +
      ['1', '2', '3', '4', '5'].map(function (n, i) {
        return '<span class="wizard-step' + (i === step ? ' active' : '') + (i < step ? ' done' : '') + '">' + n + '</span>';
      }).join('<i></i>') +
      '</div>';
  }

  function setupStorageListHTML() {
    if (!ui.setupStorages) ui.setupStorages = [];
    if (!ui.setupStorages.length) return '<div class="empty">' + tr('auth.m065') + '</div>';
    return '<div class="storage-list">' + ui.setupStorages.map(function (s, idx) {
      return '<div class="storage-row"><div class="info"><b>' + esc(s.name || s.id) + '</b><span>' + esc(s.id) + ' / ' + esc(String(s.type || '').toUpperCase()) + '</span></div>' +
        '<div class="set-actions"><button class="btn btn-sm" data-action="setup-storage-test" data-idx="' + idx + '">' + tr('auth.m067') + '</button>' +
        '<button class="btn-icon" data-action="setup-storage-edit" data-idx="' + idx + '" title="' + tr('settings.m115') + '">' + icon('edit') + '</button>' +
        '<button class="btn-icon" data-action="setup-storage-remove" data-idx="' + idx + '" title="' + tr('auth.m068') + '">' + icon('trash') + '</button></div></div>';
    }).join('') + '</div>';
  }

  async function startSetupEnvCheck(fp, pp) {
    var ob = state.onboarding;
    if (fp == null) fp = (($('#env-ffmpeg') || {}).value) || ((ob.env.ffmpeg && ob.env.ffmpeg.path) || 'ffmpeg');
    if (pp == null) pp = (($('#env-ffprobe') || {}).value) || ((ob.env.ffprobe && ob.env.ffprobe.path) || 'ffprobe');
    ob.env.checking = true;
    ui.envChecking = true;
    renderSetup();
    try {
      var query = '?ffmpeg=' + encodeURIComponent(fp) + '&ffprobe=' + encodeURIComponent(pp);
      var data = await api('/api/setup/env' + query);
      ob.env.ffmpeg = data.ffmpeg || { ok: false, path: fp, error: '' };
      ob.env.ffprobe = data.ffprobe || { ok: false, path: pp, error: '' };
      ob.env.checked = true;
    } catch (e) {
      ob.env.ffmpeg = { ok: false, path: fp, error: e.message };
      ob.env.ffprobe = { ok: false, path: pp, error: e.message };
      ob.env.checked = true;
    }
    ob.env.checking = false;
    ui.envChecking = false;
    if (routeName() === 'admin/setup') renderSetup();
  }

  function renderSetup() {
    var ob = state.onboarding || { step: 0, env: {} };
    var step = Math.max(0, Math.min(4, Number(ob.step) || 0));
    if (step >= 2 && !ui.setupAccount) {
      step = 2;
      ob.step = 2;
    }
    var body = '', foot = '', sub = '';
    if (step === 0) {
      var setupLang = state.settings.language === 'en' ? 'en' : 'zh-CN';
      sub = tr('auth.m002') + ' 1 ' + tr('auth.m003') + ' 5 ' + tr('auth.m004');
      body =
        setupSteps(step) +
        '<div class="field"><label>' + tr('auth.m005') + '</label><div class="lang-grid">' +
        '<button class="lang-card' + (setupLang === 'zh-CN' ? ' active' : '') + '" data-action="setup-lang" data-lang="zh-CN"><b>' + tr('auth.m006') + '</b><span>' + tr('auth.m007') + '</span></button>' +
        '<button class="lang-card' + (setupLang === 'en' ? ' active' : '') + '" data-action="setup-lang" data-lang="en"><b>English</b><span>' + tr('auth.m008') + '</span></button>' +
        '</div></div>';
      foot = '<div class="auth-foot"><span class="hint">' + tr('auth.m057') + '</span></div>';
    } else if (step === 1) {
      var env = ob.env || {};
      var checking = ob.env.checking || ui.envChecking;
      sub = tr('auth.m010') + ' 2 ' + tr('auth.m011') + ' 5 ' + tr('auth.m012') + ' ffmpeg 7.0' + endMark();
      var ff = env.ffmpeg || {};
      var fp = env.ffprobe || {};
      body =
        setupSteps(step) +
        '<div class="env-list">' +
        '<div class="env-item' + (checking ? '' : (ff.ok ? ' ok' : ' fail')) + '"><b>ffmpeg</b><span>' + (checking ? tr('auth.m013') + '...' : (ff.ok ? esc(ff.version) : tr('auth.m014') + ' 7.0')) + '</span></div>' +
        '<div class="env-item' + (checking ? '' : (fp.ok ? ' ok' : ' fail')) + '"><b>ffprobe</b><span>' + (checking ? tr('auth.m015') + '...' : (fp.ok ? esc(fp.version) : tr('auth.m016') + ' 7.0')) + '</span></div>' +
        '</div>' +
        '<div class="field"><label for="env-ffmpeg">ffmpeg ' + tr('auth.m017') + '</label><input class="input" id="env-ffmpeg" value="' + esc((env.ffmpeg && env.ffmpeg.path) || '/usr/bin/ffmpeg') + '"></div>' +
        '<div class="field"><label for="env-ffprobe">ffprobe ' + tr('auth.m018') + '</label><input class="input" id="env-ffprobe" value="' + esc((env.ffprobe && env.ffprobe.path) || '/usr/bin/ffprobe') + '"></div>' +
        '<p class="hint">' + tr('auth.m019') + (isEnglish() ? ' ' : '') + tr('auth.m020') + '</p>' +
        '<p class="hint" id="env-error" style="color:var(--danger);min-height:16px"></p>';
      foot =
        '<div class="set-actions" style="margin-top:4px"><button class="btn" data-action="setup-back">' + tr('auth.m021') + '</button><button class="btn" data-action="setup-env-check"' + (checking ? ' disabled' : '') + '>' + tr('auth.m022') + '</button><button class="btn btn-primary" data-action="setup-next"' + (checking || !ff.ok || !fp.ok ? ' disabled' : '') + '>' + tr('auth.m023') + '</button></div>' +
        '<div class="auth-foot"><span class="hint">' + tr('auth.m057') + '</span></div>';
    } else if (step === 2) {
      var acc = ui.setupAccount || { brand: state.brand, username: 'admin', password: '', password2: '', pageInfo: state.settings.aboutMarkdown, timezone: browserTimeZone() };
      sub = tr('auth.m025') + ' 3 ' + tr('auth.m026') + ' 5 ' + tr('auth.m027');
      body =
        setupSteps(step) +
        '<div class="field"><label for="sb">' + tr('auth.m028') + '</label><input class="input" id="sb" value="' + esc(acc.brand) + '"></div>' +
        '<div class="field"><label for="su">' + tr('auth.m029') + '</label><input class="input" id="su" value="' + esc(acc.username) + '"></div>' +
        '<div class="field"><label for="sp">' + tr('auth.m030') + '</label><input class="input" id="sp" type="password" value="' + esc(acc.password) + '" placeholder="' + tr('auth.m031') + ' 1 ' + tr('auth.m032') + '"></div>' +
        '<div class="field"><label for="sp2">' + tr('auth.m033') + '</label><input class="input" id="sp2" type="password" value="' + esc(acc.password2) + '"></div>' +
        '<div class="field"><label for="stz">' + tr('settings.m264') + '</label><select class="select" id="stz" style="max-width:300px">' + timeZoneOptions(acc.timezone || browserTimeZone()) + '</select><span class="hint">' + tr('settings.m265') + '</span></div>' +
        '<div class="field"><label for="sabout">' + tr('auth.m034') + '</label><textarea class="input" id="sabout" rows="7" placeholder="' + tr('auth.m035') + ' Markdown">' + esc(acc.pageInfo) + '</textarea><span class="hint">' + tr('auth.m036') + '</span></div>' +
        '<p class="hint" id="se" style="color:var(--danger);min-height:16px"></p>';
      foot =
        '<div class="set-actions" style="margin-top:4px"><button class="btn" data-action="setup-back">' + tr('auth.m021') + '</button><button class="btn btn-primary" data-action="setup-account-next">' + tr('auth.m076') + '</button></div>' +
        '<div class="auth-foot"><span class="hint">' + tr('auth.m057') + '</span></div>';
    } else if (step === 3) {
      sub = tr('auth.m061') + ' 4 ' + tr('auth.m062') + ' 5 ' + tr('auth.m063');
      body =
        setupSteps(step) +
        '<div class="section-title">' + tr('auth.m064') + '</div>' +
        setupStorageListHTML() +
        '<button class="btn btn-sm" style="margin-top:10px" data-action="setup-storage-add">' + icon('plus') + tr('auth.m066') + '</button>' +
        '<p class="hint" style="margin-top:12px">' + tr('auth.m065') + '</p>';
      foot =
        '<div class="set-actions" style="margin-top:4px"><button class="btn" data-action="setup-back">' + tr('auth.m021') + '</button><button class="btn btn-primary" data-action="setup-next">' + tr('auth.m076') + '</button></div>' +
        '<div class="auth-foot"><span class="hint">' + tr('auth.m057') + '</span></div>';
    } else {
      if (!ui.setupStorages) ui.setupStorages = [];
      if (!storageByIdIn(ui.setupStorages, ui.setupKeepStorage) && ui.setupKeepStorage !== 'local') ui.setupKeepStorage = 'local';
      var storageOptions = '<option value="local">' + tr('misc.m012') + '</option>' + ui.setupStorages.map(function (s) {
        return '<option value="' + esc(s.id) + '"' + (ui.setupKeepStorage === s.id ? ' selected' : '') + '>' + esc(s.name || s.id) + ' (' + esc(s.id) + ')</option>';
      }).join('');
      sub = tr('auth.m069') + ' 5 ' + tr('auth.m070') + ' 5 ' + tr('auth.m071');
      body =
        setupSteps(step) +
        '<div class="set-field"><div class="info"><b>' + tr('auth.m072') + '</b><span>' + tr('auth.m073') + '</span></div><label class="switch"><input type="checkbox" id="setup-keep-original"' + (ui.setupKeepOriginal ? ' checked' : '') + '><span class="track"></span></label></div>' +
        '<div class="field"><label for="setup-keep-storage">' + tr('auth.m074') + '</label><select class="select" id="setup-keep-storage"' + (ui.setupKeepOriginal ? '' : ' disabled') + '>' + storageOptions + '</select></div>' +
        '<p class="hint" id="se" style="color:var(--danger);min-height:16px"></p>';
      foot =
        '<div class="set-actions" style="margin-top:4px"><button class="btn" data-action="setup-back">' + tr('auth.m021') + '</button><button class="btn btn-primary" data-action="setup-submit">' + tr('auth.m075') + '</button></div>' +
        '<div class="auth-foot"><span class="hint">' + tr('auth.m057') + '</span></div>';
    }
    $('#app').innerHTML = authShell(tr('auth.m041'), sub, body, foot, { hideBrand: true });
    if (step === 1 && !ob.env.checking && !ob.env.checked) {
      setTimeout(function () {
        if (routeName() === 'admin/setup' && !state.onboarding.env.checking && !state.onboarding.env.checked) startSetupEnvCheck();
      }, 60);
    }
  }

  function setupAccountNext() {
    var brand = (($('#sb') || {}).value || '').trim() || DEFAULT_BRAND;
    var u = (($('#su') || {}).value || '').trim();
    var p = ($('#sp') || {}).value || '';
    var p2 = ($('#sp2') || {}).value || '';
    var about = (($('#sabout') || {}).value || '').trim();
    var timezone = (($('#stz') || {}).value || '').trim() || browserTimeZone();
    var err = $('#se');
    if (!u) { err.textContent = tr('auth.m042'); return; }
    if (!p || p.length < 1) { err.textContent = tr('auth.m043') + ' 1 ' + tr('auth.m044'); return; }
    if (p !== p2) { err.textContent = tr('auth.m045'); return; }
    ui.setupAccount = { brand: brand, username: u, password: p, password2: p2, pageInfo: about || state.settings.aboutMarkdown, timezone: timezone };
    state.brand = brand;
    if (about) state.settings.aboutMarkdown = about;
    state.onboarding.step = 3;
    save();
    renderSetup();
  }

  async function setupSubmit() {
    var acc = ui.setupAccount;
    var err = $('#se');
    if (!acc) {
      if (err) err.textContent = tr('auth.m077');
      return;
    }
    var keepOriginal = !!(($('#setup-keep-original') || {}).checked);
    var keepStorage = (($('#setup-keep-storage') || {}).value || 'local');
    var storages = (ui.setupStorages || []).map(function (s) {
      var copy = {};
      Object.keys(s).forEach(function (k) { copy[k] = s[k]; });
      return copy;
    });
    try {
      await api('/api/admin/setup', {
        method: 'POST',
        body: {
          username: acc.username, password: acc.password, brand: acc.brand,
          language: ui.setupLang || state.settings.language || DEFAULT_LANG,
          timezone: acc.timezone || browserTimeZone(),
          pageInfo: acc.pageInfo || state.settings.aboutMarkdown,
          storages: storages,
          keepOriginal: keepOriginal,
          keepOriginalStorage: keepOriginal ? keepStorage : 'local'
        }
      });
      state.brand = acc.brand;
      if (acc.pageInfo) state.settings.aboutMarkdown = acc.pageInfo;
      state.admin = { setup: true, username: acc.username };
      state.loggedIn = true;
      state.onboarding.step = 5;
      ui.setupAccount = null;
      ui.setupStorages = null;
      ui.setupKeepOriginal = false;
      ui.setupKeepStorage = 'local';
      await refreshAdmin();
      applyAppearance();
      toast(tr('auth.m046'));
      navigate('/admin/queue');
    } catch (e) {
      if (err) err.textContent = errorText(e);
    }
  }

  function renderLogin() {
    $('#app').innerHTML = authShell(tr('auth.m048'), tr('auth.m049'),
      '<div class="field"><label for="lu">' + tr('auth.m050') + '</label><input class="input" id="lu" autocomplete="username"></div>' +
      '<div class="field"><label for="lp">' + tr('auth.m051') + '</label><input class="input" id="lp" type="password" autocomplete="current-password"></div>' +
      '<p class="hint" id="le" style="color:var(--danger);min-height:16px"></p>',
      '<button class="btn btn-primary" data-action="login-submit">' + tr('auth.m052') + '</button>' +
      '<div class="auth-foot"><a href="/">' + tr('auth.m054') + '</a></div>');
  }

  async function loginSubmit() {
    var u = ($('#lu') || {}).value || '';
    var p = ($('#lp') || {}).value || '';
    var button = document.querySelector('[data-action="login-submit"]');
    if (button && button.disabled) return;
    setButtonBusy(button, true, tr('auth.m081'));
    setRouteLoading(true);
    var ok = false;
    try {
      await api('/api/admin/login', { method: 'POST', body: { username: u, password: p } });
      state.loggedIn = true;
      state.admin.username = u;
      await refreshAdmin();
      ok = true;
      navigate('/admin/queue');
    } catch (e) {
      var err = $('#le');
      if (err) err.textContent = errorText(e);
    } finally {
      if (!ok) {
        setButtonBusy(button, false);
        setRouteLoading(false);
      }
    }
  }

  /* ---------- 管理端骨架 ---------- */

  function navItem(id, label, iconName, active) {
    return '<a class="nav-item' + (active ? ' active' : '') + '" href="/admin/' + id + '">' + icon(iconName) + '<span>' + label + '</span></a>';
  }

  function updateOnlineCount() {
    $$('.topbar .online').forEach(function (el) {
      el.textContent = (state.listenersCount || 0) + ' ' + tr('admin.m010');
    });
    var globe = $('.online-globe b');
    if (globe) globe.textContent = state.listenersCount || 0;
  }

  function adminShell(sub, content) {
    var width = state.settings.sidebarWidth || 224;
    var sig = [state.brand, state.settings.language].join('|');
    var root = $('#app');
    var existing = root ? root.querySelector('.admin') : null;
    if (existing && existing.getAttribute('data-shell-sig') === sig) {
      existing.style.setProperty('--sidebar-w', width + 'px');
      var prevSub = existing.getAttribute('data-admin-sub') || '';
      $$('.nav-item', existing).forEach(function (item) {
        var href = item.getAttribute('href') || '';
        item.classList.toggle('active', href === '/admin/' + sub);
      });
      var main = existing.querySelector('.main-inner');
      if (main) main.innerHTML = content;
      var mainBox = existing.querySelector('.main');
      if (mainBox && prevSub !== sub) mainBox.scrollTop = 0;
      existing.setAttribute('data-admin-sub', sub);
      updateOnlineCount();
      updateBatchBody();
      syncAllSelectAll();
      return;
    }
    root.innerHTML =
      '<div class="admin" data-shell-sig="' + esc(sig) + '" data-admin-sub="' + esc(sub) + '" style="--sidebar-w:' + width + 'px">' +
      '<aside class="side" id="side">' +
      '<a class="side-brand" href="/"><b>' + esc(state.brand) + '</b><em>' + tr('admin.m001') + '</em></a>' +
      navItem('queue', tr('admin.m002'), 'layers', sub === 'queue') +
      navItem('playlists', tr('admin.m003'), 'list', sub === 'playlists') +
      navItem('library', tr('admin.m004'), 'folder', sub === 'library') +
      navItem('import', tr('admin.m005'), 'upload', sub === 'import') +
      navItem('storage', tr('admin.m013'), 'server', sub === 'storage') +
      navItem('settings', tr('admin.m006'), 'settings', sub === 'settings') +
      '<div class="side-resizer" data-resizer></div>' +
      '</aside>' +
      '<div class="drawer-veil" id="drawer-veil" data-action="close-drawer"></div>' +
      '<header class="topbar">' +
      '<button class="btn-icon menu-btn" data-action="toggle-drawer" aria-label="' + tr('admin.m009') + '">' + icon('menu') + '</button>' +
      '<span class="brand-label">' + esc(state.brand) + '</span>' +
      '<div class="topbar-right">' +
      '<span class="online">' + (state.listenersCount || 0) + ' ' + tr('admin.m010') + '</span>' +
      '<a class="btn btn-ghost btn-sm" href="/">' + icon('external') + '<span class="lbl">' + tr('admin.m011') + '</span></a>' +
      '<button class="btn btn-ghost btn-sm" data-action="logout">' + icon('logout') + '<span class="lbl">' + tr('admin.m012') + '</span></button>' +
      '</div></header>' +
      '<main class="main"><div class="main-inner">' + content + '</div></main>' +
      '</div>';
    bindSidebar();
    updateBatchBody();
    syncAllSelectAll();
  }

  function bindSidebar() {
    var resizer = $('[data-resizer]');
    if (!resizer) return;
    resizer.addEventListener('mousedown', function (e) {
      e.preventDefault();
      var startX = e.clientX;
      var startW = state.settings.sidebarWidth || 224;
      var admin = $('.admin');
      function onSidebarMove(ev) {
        var w = Math.max(180, Math.min(320, startW + ev.clientX - startX));
        state.settings.sidebarWidth = w;
        admin.style.setProperty('--sidebar-w', w + 'px');
      }
      function onSidebarUp() {
        document.removeEventListener('mousemove', onSidebarMove);
        document.removeEventListener('mouseup', onSidebarUp);
        persistSettingsNow();
      }
      document.addEventListener('mousemove', onSidebarMove);
      document.addEventListener('mouseup', onSidebarUp);
    });
  }

  function toggleDrawer(open) {
    var side = $('#side');
    var veil = $('#drawer-veil');
    if (!side || !veil) return;
    var on = open === true ? true : !side.classList.contains('open');
    side.classList.toggle('open', on);
    veil.classList.toggle('open', on);
  }

  function renderAdmin(sub) {
    if (sub === 'queue') return renderQueue();
    if (sub === 'playlists') return renderPlaylists();
    if (sub === 'library') return renderLibrary();
    if (sub === 'import') return renderImport();
    if (sub === 'storage') return renderStoragePage();
    if (sub === 'settings') return renderSettings();
    return renderQueue();
  }

  /* ---------- 队列 ---------- */

  function renderQueue() {
    var cur = currentMeta();
    var playing = !!(cur && state.current.playing);
    var pct = 0, elapsed = 0;
    if (cur) {
      elapsed = elapsedSec();
      var dur = currentDuration();
      pct = dur > 0 ? Math.min(100, elapsed / dur * 100) : 0;
    }
    var queuePage = pageData('queue', state.queue);
    var rows = queuePage.items.map(function (e, local) {
      var idx = queuePage.info.start + local;
      var m = entryMeta(e);
      if (!m) return '';
      return '<div class="queue-row" data-idx="' + idx + '">' +
        '<span class="pos">' + (idx + 1) + '</span>' +
        '<div class="info"><b>' + esc(m.title) + '</b><span>' + esc(m.artist) + (m.album ? commaSep() + esc(m.album) : '') + '</span></div>' +
        '<span class="num dur">' + fmtDur(m.track.duration) + '</span>' +
        '<div class="ops">' +
        '<button class="btn-icon" data-action="queue-up" data-idx="' + idx + '" title="' + tr('queue.m001') + '">' + icon('up') + '</button>' +
        '<button class="btn-icon" data-action="queue-down" data-idx="' + idx + '" title="' + tr('queue.m002') + '">' + icon('down') + '</button>' +
        '<button class="btn-icon" data-action="queue-remove" data-idx="' + idx + '" title="' + tr('queue.m003') + '">' + icon('trash') + '</button>' +
        '</div></div>';
    }).join('');

    var content =
      '<div class="page-head">' +
      '<div><h1>' + tr('queue.m004') + '</h1><div class="sub">' + tr('queue.m005') + '</div></div>' +
      '<div class="actions">' +
      '<button class="btn btn-sm" data-action="queue-settings">' + icon('settings') + tr('settings.m168') + '</button>' +
      '<button class="btn btn-sm" data-action="queue-add">' + icon('plus') + tr('queue.m006') + '</button>' +
      '<button class="btn btn-sm" data-action="queue-shuffle">' + icon('shuffle') + tr('queue.m007') + '</button>' +
      '<button class="btn btn-sm btn-danger" data-action="queue-clear">' + icon('trash') + tr('queue.m008') + '</button>' +
      '</div></div>' +
      '<div class="stat-row">' +
      '<div class="stat"><div class="k">' + tr('queue.m009') + '</div><div class="v">' + state.queue.length + ' ' + tr('queue.m010') + '</div></div>' +
      '<div class="stat"><div class="k">' + tr('queue.m011') + '</div><div class="v">' + state.playCount + '</div></div>' +
      '<div class="stat"><div class="k">' + tr('queue.m012') + '</div><div class="v" style="font-size:15px">' + esc(autoShuffleLabel()) + '</div></div>' +
      '<div class="stat"><div class="k">' + tr('queue.m015') + '</div><div class="v">' + (state.listenersCount || 0) + ' ' + tr('queue.m016') + '</div></div>' +
      '</div>' +
      '<div class="card now-card" style="margin-bottom:14px">' +
      (cur ?
        '<div class="now-top"><div class="cover">' + icon('music') + '</div><div class="meta"><b>' + esc(cur.title) + '</b><span>' + esc(cur.artist) + (cur.album ? commaSep() + esc(cur.album) : '') + '</span></div><div class="grow"></div>' +
        (playing ? '<span class="badge badge-ok">' + tr('queue.m017') + '</span>' : '<span class="badge badge-dim">' + tr('queue.m018') + '</span>') +
        '<button class="btn btn-sm btn-danger" data-action="queue-stop">' + icon('stop') + tr('queue.m021') + '</button></div>' +
        '<div><div class="progress"><i data-live-progress style="width:' + pct + '%"></i></div><div class="progress-meta"><span data-live-cur>' + fmtDur(elapsed) + '</span><span>' + fmtDur(currentDuration()) + '</span></div></div>' +
        '<p class="hint" style="font-size:12px">' + tr('queue.m022') + tr('queue.m023') + ' <span data-cache-live>' + esc(queueCacheText()) + '</span></p>'
        : '<div class="empty" style="padding:18px"><strong>' + tr('queue.m024') + '</strong>' + tr('queue.m025') + '<div style="margin-top:12px"><button class="btn btn-primary" data-action="queue-start">' + icon('play') + tr('queue.m026') + '</button></div><p class="hint" data-cache-live>' + esc(queueCacheText()) + '</p></div>') +
      '</div>' +
      '<div class="card" style="overflow:hidden">' +
      '<div class="panel-head"><div class="section-title" style="margin:0">' + tr('queue.m027') + '</div><button class="btn btn-sm btn-ghost" data-action="queue-add">' + icon('list') + tr('queue.m028') + '</button></div>' +
      '<div id="queue-rows">' + (rows || '<div class="empty">' + tr('queue.m029') + '</div>') + '</div>' +
      pagerHTML('queue', state.queue.length) +
      '</div>';
    adminShell('queue', content);
    bindQueueDrag();
    adminState.queueSig = queueSignature();
  }



  function openQueueAdd() {
    resetPage('queueAdd');
    renderQueueAddModal();
  }

  function renderQueueAddModal() {
    var paged = pageData('queueAdd', state.playlists);
    var rows = paged.items.map(function (p) {
      return '<div class="picker-row"><span class="t-title grow"><b>' + esc(p.name) + '</b><span>' + p.items.length + ' ' + tr('queue.m033') + '</span></span><button class="btn btn-sm" data-action="queue-add-pl" data-id="' + p.id + '">' + tr('queue.m034') + '</button></div>';
    }).join('');
    openModal(
      modalHead(tr('queue.m035'), tr('queue.m036')) +
      '<div class="modal-body"><div class="picker-list">' + (rows || '<div class="empty">' + tr('queue.m037') + '</div>') + '</div>' + pagerHTML('queueAdd', state.playlists.length) + '</div>' +
      '<div class="modal-foot"><a class="btn" href="/admin/library" data-action="modal-close">' + tr('queue.m038') + '</a><button class="btn" data-action="modal-close">' + tr('queue.m039') + '</button></div>'
    );
  }



  /* ---------- 播放列表 ---------- */

  function playlistBatchbarHTML() {
    return batchbarHTML('pl');
  }

  function renderPlaylists() {
    var pl = playlistById(ui.playlistId) || state.playlists[0];
    if (pl) ui.playlistId = pl.id;
    var valid = {};
    if (pl) pl.items.forEach(function (it) { valid[it.id] = true; });
    Object.keys(ui.plSelected).forEach(function (id) { if (!valid[id]) delete ui.plSelected[id]; });
    var list = state.playlists.map(function (p) {
      return '<div class="pl-item-row"><button class="pl-item' + (p.id === ui.playlistId ? ' active' : '') + '" data-action="pl-select" data-id="' + p.id + '">' + icon('list') + '<span class="name">' + esc(p.name) + '</span><span class="count">' + p.items.length + '</span></button>' +
        '<button class="btn-icon pl-item-more" data-action="pl-item-more" data-id="' + p.id + '" title="' + tr('playlists.m004') + '">' + icon('more') + '</button></div>';
    }).join('');

    var itemPage = pl ? pageData('playlistItems', pl.items) : null;
    var items = pl ? itemPage.items.map(function (it, local) {
      var idx = itemPage.info.start + local;
      var t = trackById(it.trackId);
      if (!t) return '';
      var sel = !!ui.plSelected[it.id];
      var lines = ['<b>' + esc(it.aliasTitle || t.title) + '</b>'];
      if (pl.showArtist && (it.aliasArtist || t.artist)) lines.push('<span class="line">' + esc(it.aliasArtist || t.artist) + '</span>');
      if (pl.showAlbum && (it.aliasAlbum || t.album)) lines.push('<span class="line">' + esc(it.aliasAlbum || t.album) + '</span>');
      return '<div class="pl-row' + (sel ? ' pl-selected' : '') + '" data-idx="' + idx + '" data-item-id="' + it.id + '" data-sel-key="pl" data-sel-id="' + it.id + '" data-sel-index="' + idx + '" role="option" aria-selected="' + (sel ? 'true' : 'false') + '">' +
        '<label class="sel-box"><input type="checkbox" data-sel-check="pl" data-sel-id="' + it.id + '"' + (sel ? ' checked' : '') + ' aria-label="' + tr('select.m001') + '"></label>' +
        '<span class="grip" title="' + tr('playlists.m001') + '">' + (idx + 1) + '</span>' +
        '<div class="info">' + lines.join('') + '</div>' +
        '<div class="ops">' +
        '<button class="btn-icon" data-action="pl-up" data-idx="' + idx + '" title="' + tr('playlists.m002') + '">' + icon('up') + '</button>' +
        '<button class="btn-icon" data-action="pl-down" data-idx="' + idx + '" title="' + tr('playlists.m003') + '">' + icon('down') + '</button>' +
        '<button class="btn-icon" data-action="pl-more" data-idx="' + idx + '" title="' + tr('playlists.m004') + '">' + icon('more') + '</button>' +
        '</div></div>';
    }).join('') : '';

    var content =
      '<div class="page-head">' +
      '<div class="page-head-lead">' + sideToggleHTML('pl') +
      '<div><h1>' + tr('playlists.m005') + '</h1><div class="sub">' + tr('playlists.m006') + '</div></div></div>' +
      '<div class="actions"><div class="common-tools">' + batchToggleHTML('pl') +
      '<button class="btn btn-sm" data-action="pl-refresh">' + icon('refresh') + tr('playlists.m060') + '</button></div>' +
      '<div class="page-actions"><button class="btn btn-sm btn-primary" data-action="pl-new">' + icon('plus') + tr('playlists.m007') + '</button></div></div>' +
      '</div>' +
      '<div class="split split-narrow' + (ui.sidePanels.pl ? ' side-hidden' : '') + '">' +
      '<aside class="card panel" data-side-panel="pl"><div class="panel-head" style="padding:0 0 10px;border-bottom:0"><div class="section-title" style="margin:0">' + tr('playlists.m008') + '</div></div><div class="pl-list">' + (list || '<div class="empty">' + tr('playlists.m009') + '</div>') + '</div></aside>' +
      '<section class="card" style="overflow:hidden">' +
      (pl ?
        '<div class="panel-head pl-head"><div><h3 style="font-size:16px;font-weight:600">' + esc(pl.name) + '</h3><div class="meta" style="font-size:12px">' + pl.items.length + ' ' + tr('playlists.m010') + '</div></div>' +
        '<div class="row">' +
        '<button class="btn btn-sm" data-action="pl-settings">' + icon('settings') + tr('settings.m168') + '</button>' +
        '<button class="btn btn-sm" data-action="pl-to-queue">' + icon('layers') + tr('playlists.m011') + '</button>' +
        '<button class="btn btn-sm" data-action="pl-add-items">' + icon('plus') + tr('playlists.m012') + '</button>' +
        '</div></div>' +
        batchHeadRowHTML('pl', tr('select.m007')) +
        '<div class="pl-items' + (transcodeBusy() ? ' list-locked' : '') + '">' + (items || '<div class="empty"><strong>' + tr('playlists.m015') + '</strong>' + tr('playlists.m016') + '</div>') + '</div>' +
        pagerHTML('playlistItems', pl.items.length)
        : '<div class="empty"><strong>' + tr('playlists.m017') + '</strong>' + tr('playlists.m018') + '</div>') +
      '</section></div>' +
      batchbarSlot('pl');
    adminShell('playlists', content);
    bindPlaylistDrag();
  }

  function renderPlSelection() {
    syncPlSelection();
  }


  function openPlSettings() {
    var pl = playlistById(ui.playlistId);
    if (!pl) return;
    openModal(
      modalHead(tr('settings.m168'), pl.name) +
      '<div class="modal-body">' +
      '<div class="set-field"><div class="info"><b>' + tr('library.m154') + '</b><span>' + tr('library.m155') + '</span></div><label class="switch"><input type="checkbox" id="pl-set-artist"' + (pl.showArtist ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '<div class="set-field"><div class="info"><b>' + tr('library.m156') + '</b><span>' + tr('library.m157') + '</span></div><label class="switch"><input type="checkbox" id="pl-set-album"' + (pl.showAlbum ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('modal.m002') + '</button><button class="btn btn-primary" data-action="pl-settings-save">' + tr('library.m146') + '</button></div>',
      false,
      { draft: true }
    );
  }

  async function savePlSettings() {
    var pl = playlistById(ui.playlistId);
    if (!pl) return;
    try {
      await api('/api/admin/playlists/' + pl.id, {
        method: 'PATCH',
        body: { showArtist: $('#pl-set-artist').checked, showAlbum: $('#pl-set-album').checked }
      });
      await refreshPlaylists();
      closeModal();
      render();
    } catch (e) { notifyError(e); }
  }

  function openPlItemMore(id) {
    var pl = playlistById(id);
    if (!pl) return;
    ui.playlistId = Number(id);
    render();
    openModal(
      modalHead(tr('playlists.m013'), pl.name) +
      '<div class="modal-body"><div class="field"><label for="pl-item-name">' + tr('playlists.m026') + '</label><input class="input" id="pl-item-name" value="' + esc(pl.name) + '"></div></div>' +
      '<div class="modal-foot"><button class="btn btn-danger" data-action="pl-item-delete" data-id="' + id + '">' + icon('trash') + tr('playlists.m014') + '</button><span class="grow"></span><button class="btn" data-action="modal-close">' + tr('modal.m002') + '</button><button class="btn btn-primary" data-action="pl-item-save" data-id="' + id + '">' + tr('library.m146') + '</button></div>',
      false,
      { draft: true }
    );
  }

  async function savePlItemMore(id) {
    var name = (($('#pl-item-name') || {}).value || '').trim();
    if (!name) return;
    try {
      await api('/api/admin/playlists/' + id, { method: 'PATCH', body: { name: name } });
      await refreshPlaylists();
      closeModal();
      render();
    } catch (e) { notifyError(e); }
  }

  function deletePlItem(id) {
    var pl = playlistById(id);
    if (!pl) return;
    confirmBox(tr('playlists.m029'), tr('playlists.m030'), tr('playlists.m031'), true, function (ok) {
      if (!ok) return;
      api('/api/admin/playlists/' + id, { method: 'DELETE' }).then(function () {
        closeModal();
        return refreshPlaylists().then(function () {
          if (!playlistById(ui.playlistId)) ui.playlistId = state.playlists[0] ? state.playlists[0].id : null;
          render();
        });
      }).catch(function (e) { notifyError(e); });
    });
  }

  function plSelect(id) {
    var n = Number(id);
    ui.playlistId = isNaN(n) ? id : n;
    ui.plSelected = {};
    ui.batchMode.pl = false;
    ui.selAnchor.pl = null;
    resetPage('playlistItems');
    render();
  }

  function openNewPlaylist() {
    openModal(
      modalHead(tr('playlists.m019')) +
      '<div class="modal-body"><div class="field"><label for="pn">' + tr('playlists.m020') + '</label><input class="input" id="pn"></div><p class="hint" id="pe" style="color:var(--danger);min-height:16px"></p></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('playlists.m021') + '</button><button class="btn btn-primary" data-action="pl-new-ok">' + tr('playlists.m022') + '</button></div>',
      false,
      { draft: true }
    );
  }


  function collectPlAddPicks() {
    $$('#veil-root [data-pick-track]').forEach(function (cb) {
      var id = cb.getAttribute('data-pick-track');
      if (cb.checked) ui.plAddPicks[id] = true;
      else delete ui.plAddPicks[id];
    });
  }

  function openPlAddItems() {
    ui.trackPickerSkip = true;
    ui.plAddPicks = {};
    resetPage('playlistAdd');
    renderPlaylistAddModal();
  }

  function renderPlaylistAddModal() {
    var pl = playlistById(ui.playlistId);
    if (!pl) return;
    var existing = {};
    pl.items.forEach(function (it) { existing[it.trackId] = true; });
    var paged = pageData('playlistAdd', state.tracks);
    var rows = paged.items.map(function (t) {
      var checked = !!ui.plAddPicks[t.id];
      return '<label class="picker-row"><input class="checkbox" type="checkbox" data-pick-track="' + esc(t.id) + '"' + (checked ? ' checked' : '') + '><span class="t-title"><b>' + esc(t.title) + '</b><span>' + esc(t.artist) + ' / ' + esc(t.dir) + (existing[t.id] ? ' / ' + tr('playlists.m087') : '') + '</span></span></label>';
    }).join('');
    openModal(
      modalHead(tr('playlists.m033'), tr('playlists.m034')) +
      '<div class="modal-body"><div class="picker-list">' + (rows || '<div class="empty">' + tr('playlists.m035') + '</div>') + '</div>' + pagerHTML('playlistAdd', state.tracks.length) +
      '<div class="set-field" style="margin-top:10px"><div class="info"><b>' + tr('playlists.m081') + '</b><span>' + tr('playlists.m082') + '</span></div><label class="switch"><input type="checkbox" id="pl-add-skip" checked><span class="track"></span></label></div>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('playlists.m036') + '</button><button class="btn btn-primary" data-action="pl-add-ok">' + tr('playlists.m037') + '</button></div>'
    );
  }



  function openPlMore(idx) {
    var pl = playlistById(ui.playlistId);
    if (!pl || !pl.items[idx]) return;
    var it = pl.items[idx];
    var t = trackById(it.trackId);
    openModal(
      modalHead(tr('playlists.m043'), (t ? t.title : '') + commaSep() + tr('playlists.m044')) +
      '<div class="modal-body">' +
      '<div class="field"><label for="pm-alias-title">' + tr('playlists.m047') + '</label><input class="input" id="pm-alias-title" value="' + esc(it.aliasTitle) + '" placeholder="' + tr('playlists.m048') + '"></div>' +
      '<div class="field"><label for="pm-alias-artist">' + tr('playlists.m051') + '</label><input class="input" id="pm-alias-artist" value="' + esc(it.aliasArtist) + '"></div>' +
      '<div class="field"><label for="pm-alias-album">' + tr('playlists.m054') + '</label><input class="input" id="pm-alias-album" value="' + esc(it.aliasAlbum) + '"></div>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn btn-danger" data-action="pl-more-remove" data-idx="' + idx + '">' + icon('trash') + tr('playlists.m055') + '</button><span class="grow"></span><button class="btn" data-action="modal-close">' + tr('playlists.m056') + '</button><button class="btn btn-primary" data-action="pl-more-save" data-idx="' + idx + '">' + tr('playlists.m057') + '</button></div>',
      true,
      { draft: true }
    );
  }



  /* ---------- 资料库 ---------- */

  function dirChildren(parent) {
    return state.dirs.filter(function (d) { return (d.parent || null) === (parent || null); });
  }
  function dirTrackCount(dir) {
    return state.tracks.filter(function (t) { return t.dir === dir; }).length;
  }

  function libraryColumns() {
    var c = state.settings.libraryColumns;
    if (!c || c.version !== 3) {
      c = { version: 3, artist: true, album: true, bitrate: true, duration: true, addedAt: false, storage: false };
    }
    return c;
  }

  function librarySort(list) {
    var out = list.slice();
    var key = ui.librarySort || 'added-desc';
    out.sort(function (a, b) {
      var av, bv;
      if (key === 'title' || key === 'title-desc') {
        var t = a.title.localeCompare(b.title, 'zh-CN');
        return key === 'title-desc' ? -t : t;
      }
      if (key === 'artist') return (a.artist || '').localeCompare(b.artist || '', 'zh-CN');
      if (key === 'album') return (a.album || '').localeCompare(b.album || '', 'zh-CN');
      if (key === 'duration' || key === 'duration-asc') {
        var d = b.duration - a.duration;
        return key === 'duration-asc' ? -d : d;
      }
      if (key === 'bitrate' || key === 'bitrate-asc') {
        var r = b.bitrate - a.bitrate;
        return key === 'bitrate-asc' ? -r : r;
      }
      if (key === 'storage' || key === 'storage-desc') {
        var st = storageName(a.originalStorage).localeCompare(storageName(b.originalStorage), 'zh-CN');
        return key === 'storage-desc' ? -st : st;
      }
      av = Number(a.addedAt) || 0;
      bv = Number(b.addedAt) || 0;
      return key === 'added-asc' ? av - bv : bv - av;
    });
    return out;
  }

  function librarySortState(key) {
    var current = ui.librarySort || 'added-desc';
    if (key === 'addedAt') {
      if (current === 'added-asc') return { active: true, desc: false };
      if (current === 'added-desc') return { active: true, desc: true };
      return { active: false, desc: false };
    }
    if (key === 'title') {
      if (current === 'title') return { active: true, desc: false };
      if (current === 'title-desc') return { active: true, desc: true };
    }
    if (key === 'bitrate') {
      if (current === 'bitrate') return { active: true, desc: true };
      if (current === 'bitrate-asc') return { active: true, desc: false };
    }
    if (key === 'duration') {
      if (current === 'duration') return { active: true, desc: true };
      if (current === 'duration-asc') return { active: true, desc: false };
    }
    if (key === 'storage') {
      if (current === 'storage') return { active: true, desc: false };
      if (current === 'storage-desc') return { active: true, desc: true };
    }
    return { active: false, desc: false };
  }

  function toggleLibrarySort(key) {
    var current = ui.librarySort || 'added-desc';
    if (key === 'addedAt') ui.librarySort = current === 'added-desc' ? 'added-asc' : 'added-desc';
    else if (key === 'title') ui.librarySort = current === 'title' ? 'title-desc' : 'title';
    else if (key === 'bitrate') ui.librarySort = current === 'bitrate' ? 'bitrate-asc' : 'bitrate';
    else if (key === 'duration') ui.librarySort = current === 'duration' ? 'duration-asc' : 'duration';
    else if (key === 'storage') ui.librarySort = current === 'storage' ? 'storage-desc' : 'storage';
    resetPage('library');
    refreshLibraryRows();
    var sel = $('#lib-sort');
    if (sel) {
      if (ui.librarySort === 'added-asc') sel.value = 'added-asc';
      else if (ui.librarySort === 'added-desc') sel.value = 'added-desc';
      else if (ui.librarySort === 'storage' || ui.librarySort === 'storage-desc') sel.value = ui.librarySort;
      else sel.value = key === 'addedAt' ? 'added-desc' : key;
    }
  }

  function libraryVisibleTracks() {
    var list = ui.search.trim() ? (ui.searchResults || []) : state.tracks.filter(function (t) { return t.dir === ui.libraryDir; });
    return librarySort(list);
  }

  function parentDirPath(path) {
    var i = String(path || '').lastIndexOf('/');
    return i < 0 ? null : path.slice(0, i);
  }

  function libraryFolderRow(d) {
    var count = dirTrackCount(d.id);
    return '<div class="pl-row lib-folder-row">' +
      '<label class="sel-box"></label>' +
      '<button class="lib-folder-main" data-action="lib-select-dir" data-dir="' + esc(d.id) + '">' + icon('folder') +
      '<span class="info"><b>' + esc(d.name) + '</b><span class="line">' + count + ' ' + tr('library.m026') + '</span></span></button>' +
      '<div class="ops"><button class="btn-icon" data-action="dir-more" data-dir="' + esc(d.id) + '" title="' + tr('library.m071') + '">' + icon('more') + '</button></div>' +
      '</div>';
  }

  function libGridStyle(cols) {
    var common = ['26px', 'minmax(180px,1fr)'];
    if (cols.bitrate) common.push('var(--lib-bitrate-w)');
    if (cols.duration) common.push('var(--lib-duration-w)');
    if (cols.storage) common.push('var(--lib-storage-w)');
    if (cols.addedAt) common.push('var(--lib-added-w)');
    common.push('84px');
    return '--lib-bitrate-w:' + libColWidths.bitrate + 'px;--lib-duration-w:' + libColWidths.duration + 'px;--lib-storage-w:' + libColWidths.storage + 'px;--lib-added-w:' + libColWidths.addedAt + 'px;--lib-cols:' + common.join(' ') + ';--lib-cols-batch:22px ' + common.join(' ') + ';';
  }

  function librarySortLabel(key) {
    var st = librarySortState(key);
    return '<span class="lib-sort-mark">' + (st.active ? (st.desc ? '↓' : '↑') : '') + '</span>';
  }

  function libraryTableHeadHTML(cols) {
    function libHead(key, label, resizable) {
      var st = librarySortState(key);
      var grip = resizable ? '<span class="col-grip" data-action="lib-col-grip" data-col="' + key + '" aria-hidden="true"></span>' : '';
      return '<button type="button" class="lib-col lib-sort' + (st.active ? ' sorted' : '') + '" data-action="lib-sort-col" data-key="' + key + '">' + label + librarySortLabel(key) + grip + '</button>';
    }
    return '<div class="tbl-head lib-thead">' +
      selectAllHeadHTML('lib') + '<span class="lib-head-icon"></span>' +
      libHead('title', tr('library.m016'), false) +
      (cols.bitrate ? libHead('bitrate', tr('library.m017'), true) : '') +
      (cols.duration ? libHead('duration', tr('library.m018'), true) : '') +
      (cols.storage ? libHead('storage', tr('library.m209'), true) : '') +
      (cols.addedAt ? libHead('addedAt', tr('library.m019'), true) : '') +
      '<span class="ops-head">' + tr('library.m020') + '</span></div>';
  }

  function trackStorageCell(t) {
    if (!t.originalKept) return '<span class="num lib-storage dim">-</span>';
    var name = t.originalPath ? tr('storage.m017') : storageName(t.originalStorage);
    var badge = '';
    if (t.remoteState === 'failed') badge = ' <span class="badge badge-danger">' + tr('library.m206') + '</span>';
    else if (t.remoteState === 'pending') badge = ' <span class="badge badge-warn">' + tr('library.m207') + '</span>';
    return '<span class="num lib-storage" title="' + esc(name) + '">' + esc(name) + badge + '</span>';
  }

  function libraryTrackRow(t, idx, cols) {
    var sel = !!ui.selected[t.id];
    var lines = '';
    if (cols.artist && t.artist) lines += '<span class="line">' + esc(t.artist) + '</span>';
    if (cols.album && t.album) lines += '<span class="line">' + esc(t.album) + '</span>';
    if (ui.search.trim()) lines += '<span class="line">' + tr('library.m158') + ' ' + esc(t.dir) + '</span>';
    var meta = [];
    if (cols.bitrate) meta.push('<span class="num lib-bitrate">' + t.bitrate + ' kbps</span>');
    if (cols.duration) meta.push('<span class="num lib-duration">' + fmtDur(t.duration) + '</span>');
    if (cols.storage) meta.push(trackStorageCell(t));
    if (cols.addedAt) meta.push('<span class="num lib-addedAt">' + fmtAgo(t.addedAt) + '</span>');
    var mobileMeta = [];
    if (cols.bitrate) mobileMeta.push('<span>' + t.bitrate + ' kbps</span>');
    if (cols.duration) mobileMeta.push('<span>' + fmtDur(t.duration) + '</span>');
    if (cols.storage) mobileMeta.push(trackStorageCell(t));
    if (cols.addedAt) mobileMeta.push('<span>' + fmtAgo(t.addedAt) + '</span>');
    var remoteOps = t.remoteState === 'failed' ? '<button class="btn-icon warn" data-action="track-retry-upload" data-id="' + esc(t.id) + '" title="' + tr('library.m159') + '">' + icon('upload') + '</button>' : '';
    return '<div class="tbl-row lib-track-row' + (sel ? ' selected' : '') + '" data-row="' + esc(t.id) + '" data-sel-key="lib" data-sel-id="' + esc(t.id) + '" data-sel-index="' + idx + '" role="option" aria-selected="' + (sel ? 'true' : 'false') + '">' +
      '<label class="sel-box"><input type="checkbox" data-sel-check="lib" data-sel-id="' + esc(t.id) + '"' + (sel ? ' checked' : '') + ' aria-label="' + tr('select.m001') + '"></label>' +
      '<span class="lib-icon">' + icon('music') + '</span>' +
      '<div class="t-title"><b>' + esc(t.title) + '</b>' + lines + '</div>' +
      meta.join('') +
      '<div class="ops">' + remoteOps +
      '<button class="btn-icon" data-action="track-queue" data-id="' + esc(t.id) + '" title="' + tr('library.m005') + '">' + icon('layers') + '</button>' +
      '<button class="btn-icon" data-action="lib-more" data-id="' + esc(t.id) + '" title="' + tr('library.m006') + '">' + icon('more') + '</button>' +
      '</div>' +
      '<div class="meta-mobile">' + mobileMeta.join('') + '</div>' +
      '</div>';
  }

  function libraryTableHTML(tracks) {
    var cols = libraryColumns();
    return '<div class="tbl lib-table" style="' + libGridStyle(cols) + '">' +
      libraryTableHeadHTML(cols) +
      '<div class="lib-tbody">' + tracks.map(function (t, i) { return libraryTrackRow(t, i, cols); }).join('') + '</div>' +
      '</div>';
  }

  function libraryListHTML() {
    var searching = !!ui.search.trim();
    var folders = searching ? [] : dirChildren(ui.libraryDir);
    var tracks = libraryVisibleTracks();
    if (!folders.length && !tracks.length) {
      return '<div class="empty"><strong>' + tr('library.m002') + '</strong>' + tr('library.m003') + '</div>';
    }
    var paged = pageData('library', tracks);
    var out = '';
    var parent = searching ? null : parentDirPath(ui.libraryDir);
    if (parent !== null) {
      out += '<div class="pl-row lib-folder-row">' +
        '<label class="sel-box"></label>' +
        '<button class="lib-folder-main" data-action="lib-breadcrumb" data-dir="' + esc(parent) + '"><span class="lib-up-icon">' + icon('up') + '</span>' +
        '<span class="info"><b>' + tr('library.m063') + '</b></span></button>' +
        '<div class="ops"></div></div>';
    }
    out += folders.map(libraryFolderRow).join('');
    if (tracks.length) out += libraryTableHTML(paged.items) + pagerHTML('library', tracks.length);
    return out;
  }

  function libraryBreadcrumb() {
    var path = ui.libraryDir || '';
    var parts = path.split('/').filter(Boolean);
    var out = '<div class="breadcrumb"><button class="crumb" data-action="lib-breadcrumb" data-dir="' + esc(parts[0] || '') + '">' + icon('folder') + esc(parts[0] || tr('library.m160')) + '</button>';
    var acc = parts[0] || '';
    for (var i = 1; i < parts.length; i++) {
      acc += '/' + parts[i];
      out += '<span class="crumb-sep">/</span><button class="crumb" data-action="lib-breadcrumb" data-dir="' + esc(acc) + '">' + esc(parts[i]) + '</button>';
    }
    return out + '</div>';
  }

  function batchToggleHTML(key, label) {
    return '<button class="btn btn-sm batch-toggle' + (ui.batchMode[key] ? ' active' : '') + '" data-action="batch-mode" data-key="' + key + '" aria-pressed="' + (ui.batchMode[key] ? 'true' : 'false') + '">' + icon('list') + (label || tr('select.m001')) + '</button>';
  }

  function sideToggleHTML(key) {
    var hidden = !!ui.sidePanels[key];
    var title = key === 'pl'
      ? tr(hidden ? 'playlists.m089' : 'playlists.m088')
      : tr(hidden ? 'library.m148' : 'library.m147');
    return '<button class="btn btn-sm side-toggle' + (hidden ? ' active' : '') + '" data-action="toggle-side-panel" data-key="' + key + '" aria-pressed="' + (hidden ? 'true' : 'false') + '" title="' + title + '" aria-label="' + title + '">' + icon('panel-left') + '</button>';
  }

  function renderLibrary() {
    var searchActive = ui.searchResults !== null;
    var total = searchActive ? (ui.searchTotal || ui.searchResults.length) : (state.tracksTotal || state.tracks.length);
    var truncated = searchActive ? !!ui.searchTruncated : !!state.tracksTruncated;
    var sortOpts = [
      ['added-desc', tr('library.m161')],
      ['added-asc', tr('library.m162')],
      ['title', tr('library.m163')],
      ['artist', tr('library.m164')],
      ['album', tr('library.m165')],
      ['duration', tr('library.m166')],
      ['bitrate', tr('library.m167')],
      ['storage', tr('library.m209') + ' ↑'],
      ['storage-desc', tr('library.m209') + ' ↓']
    ].map(function (o) { return '<option value="' + o[0] + '"' + (ui.librarySort === o[0] ? ' selected' : '') + '>' + o[1] + '</option>'; }).join('');
    var content =
      '<div class="page-head">' +
      '<div><h1>' + tr('library.m007') + '</h1><div class="sub">' + total + ' ' + tr('library.m008') + state.dirs.length + ' ' + tr('library.m009') + '</div>' +
      (truncated ? '<div class="hint" style="margin-top:4px">' + tr('library.m211', { limit: TRACK_FETCH_MAX }) + '</div>' : '') + '</div>' +
      '<div class="actions"><div class="common-tools">' +
      batchToggleHTML('lib') +
      '<button class="btn btn-sm" data-action="lib-refresh">' + icon('refresh') + tr('library.m083') + '</button>' +
      '</div><div class="page-actions">' +
      '<button class="btn btn-sm" data-action="lib-settings">' + icon('settings') + tr('settings.m168') + '</button>' +
      '<button class="btn btn-sm" data-action="new-dir">' + icon('plus') + tr('library.m010') + '</button>' +
      '<button class="btn btn-sm" data-action="lib-upload">' + icon('upload') + tr('library.m011') + '</button>' +
      '</div></div></div>' +
      '<section class="card lib-card">' +
      '<div class="lib-crumb-row">' + libraryBreadcrumb() +
      '<button class="btn-icon lib-dir-more" data-action="dir-more" data-dir="' + esc(ui.libraryDir) + '" title="' + tr('library.m071') + '">' + icon('more') + '</button>' +
      '</div>' +
      '<div class="panel-head lib-toolbar">' +
      '<div class="search grow" style="max-width:300px">' + icon('search') + '<input class="input" id="lib-search" placeholder="' + tr('library.m169') + '" value="' + esc(ui.search) + '"></div>' +
      '<div class="lib-toolbar-end">' +
      '<select class="select" id="lib-sort" style="max-width:170px">' + sortOpts + '</select>' +
      '<span class="dim" style="font-size:12.5px" id="lib-visible-count">' + libraryVisibleTracks().length + ' ' + tr('library.m026') + '</span>' +
      '</div></div>' +
      '<div class="lib-list' + (transcodeBusy() ? ' list-locked' : '') + '" id="lib-rows">' + libraryListHTML() + '</div>' +
      '</section>' +
      batchbarSlot('lib');
    adminShell('library', content);
  }

  function refreshLibraryRows() {
    var box = $('#lib-rows');
    if (!box) { renderLibrary(); return; }
    box.innerHTML = libraryListHTML();
    var count = $('#lib-visible-count');
    if (count) count.textContent = libraryVisibleTracks().length + ' ' + tr('library.m026');
    syncSelectionUI('lib');
  }

  function openLibrarySettings() {
    var c = libraryColumns();
    function setting(id, title, desc, checked) {
      return '<div class="set-field"><div class="info"><b>' + title + '</b><span>' + desc + '</span></div><label class="switch"><input type="checkbox" id="' + id + '"' + (checked ? ' checked' : '') + '><span class="track"></span></label></div>';
    }
    openModal(
      modalHead(tr('settings.m168'), tr('library.m194')) +
      '<div class="modal-body">' +
      setting('lib-set-artist', tr('library.m154'), tr('library.m155'), c.artist) +
      setting('lib-set-album', tr('library.m156'), tr('library.m157'), c.album) +
      setting('lib-set-bitrate', tr('library.m195'), tr('library.m198'), c.bitrate) +
      setting('lib-set-duration', tr('library.m196'), tr('library.m198'), c.duration) +
      setting('lib-set-storage', tr('library.m209'), tr('library.m210'), c.storage) +
      setting('lib-set-added', tr('library.m197'), tr('library.m198'), c.addedAt) +
      '<p class="hint">' + tr('library.m199') + '</p>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('modal.m002') + '</button><button class="btn btn-primary" data-action="lib-settings-save">' + tr('library.m146') + '</button></div>',
      false,
      { draft: true }
    );
  }

  async function saveLibrarySettings() {
    state.settings.libraryColumns = {
      version: 3,
      artist: $('#lib-set-artist').checked,
      album: $('#lib-set-album').checked,
      bitrate: $('#lib-set-bitrate').checked,
      duration: $('#lib-set-duration').checked,
      storage: $('#lib-set-storage').checked,
      addedAt: $('#lib-set-added').checked
    };
    if (!(await persistSettingsNow())) return;
    closeModal();
    render();
  }

  function runLibrarySearch() {
    var q = ui.search.trim();
    ui.selected = {};
    ui.selAnchor.lib = null;
    resetPage('library');
    if (!q) {
      ui.searchResults = null;
      ui.searchTotal = 0;
      ui.searchTruncated = false;
      refreshLibraryRows();
      return;
    }
    var seq = (ui.searchSeq || 0) + 1;
    ui.searchSeq = seq;
    fetchAllTracks(q).then(function (res) {
      if (ui.searchSeq !== seq) return;
      ui.searchResults = res.tracks;
      ui.searchTotal = res.total;
      ui.searchTruncated = res.truncated;
      refreshLibraryRows();
    }).catch(function (e) { notifyError(e); });
  }

  function openLibTarget(move) {
    var ids = Object.keys(ui.selected);
    if (!ids.length) return;
    ui.libTargetMove = !!move;
    var opts = state.dirs.map(function (d) {
      return '<option value="' + d.dirId + '"' + (d.id === ui.libraryDir ? ' selected' : '') + '>' + esc(d.id) + '</option>';
    }).join('');
    openModal(
      modalHead(move ? tr('library.m150') : tr('library.m152'), tr('library.m175', { n: ids.length })) +
      '<div class="modal-body"><div class="field"><label for="lib-target-dir">' + tr('library.m176') + '</label><select class="select" id="lib-target-dir">' + opts + '</select></div>' +
      '<p class="hint" id="lib-target-error" style="color:var(--danger);min-height:16px"></p></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-primary" data-action="lib-target-ok">' + tr('library.m146') + '</button></div>',
      false,
      { draft: true }
    );
  }

  async function doLibTarget() {
    var ids = Object.keys(ui.selected);
    var dirId = Number(($('#lib-target-dir') || {}).value);
    if (!ids.length || isNaN(dirId)) return;
    try {
      var path = ui.libTargetMove ? 'batch-move' : 'batch-copy';
      await api('/api/admin/tracks/' + path, { method: 'POST', body: { ids: ids, dirId: dirId } });
      ui.selected = {};
      ui.batchMode.lib = false;
      await Promise.all([refreshTracks(), refreshDirs()]);
      closeModal();
      toast(ui.libTargetMove ? tr('library.m177', { n: ids.length }) : tr('library.m178', { n: ids.length }));
      render();
    } catch (e) {
      var err = $('#lib-target-error');
      if (err) err.textContent = errorText(e);
    }
  }

  function bitrateOptionsHTML(selected) {
    var current = Number(selected) || 128;
    var rates = [64, 96, 128, 160, 192, 256, 320];
    if (rates.indexOf(current) < 0) rates.push(current);
    rates.sort(function (a, b) { return a - b; });
    return rates.map(function (r) {
      return '<option value="' + r + '"' + (r === current ? ' selected' : '') + '>' + r + ' kbps</option>';
    }).join('');
  }

  function openLibRetranscode() {
    var ids = Object.keys(ui.selected);
    if (!ids.length) return;
    guardQueueForRetranscode(ids, openLibRetranscodeForm);
  }

  function openLibRetranscodeForm() {
    var ids = Object.keys(ui.selected);
    if (!ids.length) return;
    openModal(
      retranscodeHead(tr('library.m175', { n: ids.length })) +
      '<div class="modal-body"><div class="field"><label for="lib-retrans-rate">' + tr('library.m179') + '</label><select class="select" id="lib-retrans-rate">' + bitrateOptionsHTML(state.settings.bitrate) + '</select></div>' +
      '<p class="hint">' + tr('library.m180') + '</p><p class="hint" id="lib-retrans-error" style="color:var(--danger);min-height:16px"></p></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-primary" data-action="lib-retrans-ok">' + tr('library.m181') + '</button></div>',
      false,
      { draft: true }
    );
  }

  async function doLibRetranscode() {
    var ids = Object.keys(ui.selected);
    var bitrate = Number(($('#lib-retrans-rate') || {}).value);
    if (!ids.length) return;
    try {
      var res = await api('/api/admin/tracks/batch-retranscode', { method: 'POST', body: { ids: ids, bitrate: bitrate } });
      var skipped = res.skipped || [];
      ids.forEach(function (id) { if (skipped.indexOf(id) < 0) ui.transcodePending[id] = true; });
      ui.selected = {};
      ui.batchMode.lib = false;
      closeModal();
      toast(tr('library.m182', { n: res.queued || 0, skipped: skipped.length }));
      if (transcodeBusy()) render();
    } catch (e) {
      var err = $('#lib-retrans-error');
      if (err) err.textContent = errorText(e);
    }
  }

  async function retryTrackUpload(id) {
    try {
      await api('/api/admin/tracks/' + id + '/retry-upload', { method: 'POST', body: {} });
      await refreshTracks();
      toast(tr('library.m183'));
      render();
    } catch (e) { notifyError(e); }
  }

  function libraryUpload() {
    var input = document.createElement('input');
    input.type = 'file';
    input.accept = 'audio/*';
    input.multiple = true;
    input.addEventListener('change', function () {
      var files = Array.prototype.slice.call(input.files || []);
      if (!files.length) return;
      var dir = state.dirs.filter(function (d) { return d.id === ui.libraryDir; })[0];
      startUpload(files, dir ? dir.dirId : null);
    });
    input.click();
  }

  function openBatchDelete() {
    var ids = Object.keys(ui.selected);
    if (!ids.length) return;
    var current = 0, queued = 0, playlists = {};
    ids.forEach(function (id) {
      var refs = findRefs(id);
      if (refs.current) current++;
      if (refs.queue) queued++;
      refs.playlists.forEach(function (p) { playlists[p.name] = true; });
    });
    var notes = [];
    if (current) notes.push(tr('library.m086'));
    if (queued) notes.push(tr('library.m087', { n: queued }));
    var plNames = Object.keys(playlists);
    if (plNames.length) notes.push(tr('library.m088', { names: plNames.join(listSep()) }));
    notes.push(tr('library.m089'));
    openModal(
      modalHead(tr('library.m085'), tr('library.m090', { n: ids.length })) +
      '<div class="modal-body">' + notes.map(function (line) { return '<p class="hint">' + esc(line) + '</p>'; }).join('') + '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-danger" data-action="batch-delete-ok">' + tr('library.m091') + '</button></div>'
    );
  }

  async function doBatchDelete() {
    var ids = Object.keys(ui.selected);
    if (!ids.length) return;
    try {
      await api('/api/admin/tracks/batch-delete', { method: 'POST', body: { ids: ids, confirmRefs: true } });
      ui.selected = {};
      ui.batchMode.lib = false;
      ui.selAnchor.lib = null;
      closeModal();
      await refreshAdmin();
      toast(tr('library.m092'));
      render();
      maybeOpenRemoteCleanup();
    } catch (e) { showErrorDetail(e); }
  }

  function errorText(e) {
    if (!e) return '';
    if (!e.detail) return e.message || '';
    var en = window.TMR_I18N && window.TMR_I18N.currentLang() === 'en';
    return en ? (e.message || '') + ': ' + e.detail : (e.message || '') + '（' + e.detail + '）';
  }

  function notifyError(e) {
    if (!e) return;
    if (!e.detail) { toast(e.message || tr('events.m033')); return; }
    showErrorDetail(e);
  }

  function showErrorDetail(e) {
    if (!e || !e.detail) { toast((e && e.message) || tr('events.m033')); return; }
    openModal(
      modalHead(tr('library.m189'), e.message) +
      '<div class="modal-body"><pre class="error-detail">' + esc(e.detail) + '</pre></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button></div>'
    );
  }

  function findRefs(trackId) {
    var refs = { queue: false, current: state.current.trackId === trackId, playlists: [] };
    refs.queue = state.queue.some(function (e) { return e.trackId === trackId; });
    state.playlists.forEach(function (p) {
      if (p.items.some(function (it) { return it.trackId === trackId; })) refs.playlists.push({ id: p.id, name: p.name });
    });
    return refs;
  }

  function renderRefsModal() {
    var t = trackById(ui.refsTrack);
    if (!t) { closeModal(); return; }
    var refs = findRefs(t.id);
    var hasRefs = refs.queue || refs.current || refs.playlists.length > 0;
    var body = '';
    if (refs.current) body += '<div class="ref-item"><div class="grow"><b>' + tr('library.m034') + '</b><br><span>' + tr('library.m035') + '</span></div><button class="btn btn-sm" data-action="ref-remove" data-kind="current">' + tr('library.m036') + '</button></div>';
    if (refs.queue) body += '<div class="ref-item"><div class="grow"><b>' + tr('library.m037') + '</b><br><span>' + tr('library.m038') + '</span></div><button class="btn btn-sm" data-action="ref-remove" data-kind="queue">' + tr('library.m039') + '</button></div>';
    refs.playlists.forEach(function (p) {
      body += '<div class="ref-item"><div class="grow"><b>' + esc(p.name) + '</b><br><span>' + tr('library.m040') + '</span></div><button class="btn btn-sm" data-action="ref-remove" data-kind="playlist" data-pid="' + p.id + '">' + tr('library.m041') + '</button></div>';
    });
    openModal(
      modalHead(tr('library.m042'), tr('library.m043')) +
      '<div class="modal-body">' +
      '<div class="ref-item"><div class="grow"><b>' + esc(t.title) + '</b><br><span>' + esc(t.artist) + commaSep() + fmtDur(t.duration) + '</span></div></div>' +
      (body || '<p class="hint">' + tr('library.m044') + '</p>') +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-danger" data-action="delete-confirm"' + (hasRefs ? ' disabled' : '') + '>' + tr('library.m046') + '</button></div>'
    );
  }



  function openPlaylistPicker(trackIds) {
    if (!trackIds.length) return;
    ui.picker = {
      action: 'add', kind: 'tracks', trackIds: trackIds.slice(), itemIds: [],
      sourcePlaylistId: null, targetID: null, selected: {}, skipDuplicates: true, name: ''
    };
    resetPage('playlistTargets');
    renderPlaylistPicker();
  }

  function openPlaylistTransferPicker(move) {
    var ids = selectedPlItemIDs();
    if (!ids.length) return;
    var source = ui.playlistId;
    var targets = state.playlists.filter(function (p) { return p.id !== source; });
    ui.picker = {
      action: move ? 'move' : 'copy', kind: 'items', trackIds: [], itemIds: ids,
      sourcePlaylistId: source, targetID: targets[0] ? targets[0].id : null,
      selected: {}, skipDuplicates: true, name: ''
    };
    resetPage('playlistTargets');
    renderPlaylistPicker();
  }

  function renderPlaylistPicker() {
    var p = ui.picker;
    if (!p) return;
    var isAdd = p.action === 'add';
    var title = isAdd ? tr('library.m050') : (p.action === 'move' ? tr('playlists.m064') : tr('playlists.m065'));
    var count = isAdd ? p.trackIds.length : p.itemIds.length;
    var sub = isAdd ? tr('library.m051') : tr('playlists.m073', { n: count });
    var targets = state.playlists.filter(function (pl) { return isAdd || pl.id !== p.sourcePlaylistId; });
    var paged = pageData('playlistTargets', targets);
    var rows = paged.items.map(function (pl) {
      var checked = isAdd ? !!p.selected[pl.id] : Number(p.targetID) === Number(pl.id);
      return '<label class="picker-row"><input class="checkbox" type="' + (isAdd ? 'checkbox' : 'radio') + '" name="picker-target" data-pick-pl="' + pl.id + '"' + (checked ? ' checked' : '') + '><span class="t-title"><b>' + esc(pl.name) + '</b><span>' + pl.items.length + ' ' + tr('library.m049') + '</span></span></label>';
    }).join('');
    openModal(
      modalHead(title, sub) +
      '<div class="modal-body">' +
      '<div class="picker-list">' + (rows || '<div class="empty">' + tr('library.m052') + '</div>') + '</div>' + pagerHTML('playlistTargets', targets.length) +
      '<div class="field" style="margin-top:12px"><label for="picker-new-name">' + tr('playlists.m083') + '</label><div class="row"><input class="input" id="picker-new-name" placeholder="' + tr('playlists.m084') + '" value="' + esc(p.name || '') + '"><button class="btn btn-sm" data-action="picker-create">' + tr('playlists.m085') + '</button></div></div>' +
      '<div class="set-field" style="margin-top:8px"><div class="info"><b>' + tr('playlists.m081') + '</b><span>' + tr('playlists.m082') + '</span></div><label class="switch"><input type="checkbox" id="picker-skip"' + (p.skipDuplicates ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '<p class="hint" id="picker-error" style="color:var(--danger);min-height:16px"></p>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('modal.m002') + '</button><button class="btn btn-primary" data-action="picker-ok">' + (isAdd ? tr('library.m054') : (p.action === 'move' ? tr('playlists.m064') : tr('playlists.m065'))) + '</button></div>'
    );
  }

  function syncPickerState() {
    var p = ui.picker;
    if (!p) return;
    var skip = $('#picker-skip');
    if (skip) p.skipDuplicates = !!skip.checked;
    var name = $('#picker-new-name');
    if (name) p.name = name.value;
    var isAdd = p.action === 'add';
    $$('#veil-root [data-pick-pl]').forEach(function (cb) {
      var pid = cb.getAttribute('data-pick-pl');
      if (isAdd) {
        if (cb.checked) p.selected[pid] = true;
        else delete p.selected[pid];
      } else if (cb.checked) {
        p.targetID = Number(pid);
      }
    });
  }

  async function createPickerPlaylist() {
    var p = ui.picker;
    if (!p) return;
    syncPickerState();
    var name = (($('#picker-new-name') || {}).value || '').trim();
    if (!name) { $('#picker-error').textContent = tr('playlists.m023'); return; }
    try {
      var res = await api('/api/admin/playlists', { method: 'POST', body: { name: name } });
      await refreshPlaylists();
      var id = res.playlist ? res.playlist.id : null;
      if (id != null) {
        if (p.action === 'add') p.selected[id] = true;
        else p.targetID = id;
      }
      p.name = '';
      renderPlaylistPicker();
    } catch (e) {
      var err = $('#picker-error');
      if (err) err.textContent = errorText(e);
    }
  }

  async function submitPlaylistPicker() {
    var p = ui.picker;
    if (!p) return;
    syncPickerState();
    var err = $('#picker-error');
    try {
      if (p.action === 'add') {
        var targets = Object.keys(p.selected);
        if (!targets.length) { if (err) err.textContent = tr('library.m052'); return; }
        var added = 0, skipped = 0;
        for (var i = 0; i < targets.length; i++) {
          var res = await api('/api/admin/playlists/' + targets[i] + '/items', {
            method: 'POST', body: { trackIds: p.trackIds, skipDuplicates: p.skipDuplicates }
          });
          added += res.added || 0;
          skipped += res.skipped || 0;
        }
        ui.selected = {};
        ui.batchMode.lib = false;
        ui.selAnchor.lib = null;
        await refreshPlaylists();
        closeModal();
        toast(tr('library.m055') + ' ' + added + ' ' + tr('library.m056') + (skipped ? commaSep() + tr('library.m057') + ' ' + skipped + ' ' + tr('library.m058') : ''));
      } else {
        if (!p.targetID) { if (err) err.textContent = tr('playlists.m072'); return; }
        var transfer = await api('/api/admin/playlists/' + p.sourcePlaylistId + '/items/copy', {
          method: 'POST', body: {
            itemIds: p.itemIds, targetPlaylistId: p.targetID, move: p.action === 'move', skipDuplicates: p.skipDuplicates
          }
        });
        ui.plSelected = {};
        ui.batchMode.pl = false;
        ui.selAnchor.pl = null;
        await refreshPlaylists();
        closeModal();
        var base = p.action === 'move' ? tr('playlists.m077') : tr('playlists.m078');
        var extra = transfer.skipped ? commaSep() + tr('playlists.m079', { n: transfer.skipped }) : '';
        toast(base + ' ' + (transfer.added || 0) + ' ' + tr('playlists.m080') + extra);
      }
      ui.picker = null;
      render();
    } catch (e) {
      if (err) err.textContent = errorText(e);
      else notifyError(e);
    }
  }


  function defaultLibraryDir() {
    return state.dirs.filter(function (d) { return d.system; })[0] || state.dirs[0] || null;
  }

  function openNewDir(defaultParent) {
    var fallback = defaultLibraryDir();
    var selected = defaultParent || (state.dirs.some(function (d) { return d.id === ui.libraryDir; }) ? ui.libraryDir : (fallback ? fallback.id : ''));
    var parents = state.dirs.map(function (d) { return '<option value="' + esc(d.id) + '"' + (d.id === selected ? ' selected' : '') + '>' + esc(d.id) + '</option>'; }).join('');
    openModal(
      modalHead(tr('library.m059'), tr('library.m060')) +
      '<div class="modal-body">' +
      '<div class="field"><label for="dn">' + tr('library.m061') + '</label><input class="input" id="dn" placeholder="' + tr('library.m062') + ' 2024"></div>' +
      '<div class="field"><label for="dp">' + tr('library.m063') + '</label><select class="select" id="dp">' + parents + '</select></div>' +
      '<p class="hint" id="de" style="color:var(--danger);min-height:16px"></p>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m065') + '</button><button class="btn btn-primary" data-action="new-dir-ok">' + tr('library.m066') + '</button></div>',
      false,
      { draft: true }
    );
  }


  function openLibMore(id) {
    var t = trackById(id);
    if (!t) return;
    openModal(
      modalHead(tr('library.m071'), t.title) +
      '<div class="modal-body">' +
      '<div class="field"><label for="lm-title">' + tr('library.m072') + '</label><input class="input" id="lm-title" value="' + esc(t.title) + '"></div>' +
      '<div class="field"><label for="lm-artist">' + tr('library.m073') + '</label><input class="input" id="lm-artist" value="' + esc(t.artist) + '"></div>' +
      '<div class="field"><label for="lm-album">' + tr('library.m074') + '</label><input class="input" id="lm-album" value="' + esc(t.album) + '"></div>' +
      '<p class="hint">' + tr('library.m075') + '</p>' +
      '<div class="set-block" style="margin-top:14px"><h3>' + tr('library.m109') + '</h3><button class="btn btn-sm" id="lib-original-open" data-action="lib-original-open" data-id="' + id + '" disabled>' + icon('music') + tr('library.m110') + '</button></div>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn btn-sm" data-action="lib-more-playlist" data-id="' + id + '">' + icon('plus') + tr('library.m076') + '</button><button class="btn btn-sm" data-action="lib-more-retrans" data-id="' + id + '">' + icon('refresh') + tr('library.m077') + '</button><button class="btn btn-sm btn-danger" data-action="lib-more-delete" data-id="' + id + '">' + icon('trash') + tr('library.m078') + '</button><span class="grow"></span><button class="btn" data-action="modal-close">' + tr('library.m079') + '</button><button class="btn btn-primary" data-action="lib-save-meta" data-id="' + id + '">' + tr('library.m080') + '</button></div>',
      true,
      { draft: true }
    );
    loadLibOriginal(id);
  }

  async function loadLibOriginal(id) {
    ui.originalTrack = id;
    try {
      var res = await api('/api/admin/tracks/' + id + '/original');
      var button = $('#lib-original-open');
      if (ui.originalTrack !== id || !button) return;
      ui.originalInfo = res.original || null;
      button.disabled = false;
      button.innerHTML = icon('music') + tr(ui.originalInfo ? 'library.m109' : 'library.m192');
    } catch (e) {
      var button = $('#lib-original-open');
      if (button) {
        button.disabled = true;
        button.innerHTML = icon('music') + tr('library.m111');
        button.title = e.message;
      }
    }
  }

  function openOriginalSourceModal(id) {
    var track = trackById(id);
    if (!track) return;
    if (!ui.originalInfo || !ui.originalInfo.originalKept) {
      chooseOriginalUpload(id);
      return;
    }
    pushModal(
      modalHead(tr('library.m109'), track.title) +
      '<div class="modal-body">' + originalInfoHTML(ui.originalInfo) + '</div>' +
      '<div class="modal-foot"><button class="btn btn-primary" data-action="modal-close">' + tr('library.m079') + '</button></div>',
      true
    );
  }

  function originalInfoHTML(info) {
    if (!info) return '<p class="hint">' + tr('library.m111') + '</p>';
    var rows = [
      [tr('library.m112'), fmtDur((Number(info.durationMs) || 0) / 1000)],
      [tr('library.m113'), fmtSize((Number(info.sizeBytes) || 0) / 1048576)],
      [tr('library.m114'), info.originalKept ? fmtSize((Number(info.originalSizeBytes) || 0) / 1048576) : tr('library.m115')],
      [tr('library.m116'), esc(info.sourceSha256 || '-')],
      [tr('library.m117'), esc(info.originalName || '-')],
      [tr('library.m118'), esc((info.storageName || info.storageId || 'local') + ' (' + (info.storageId || 'local') + ')')]
    ];
    var exists = [];
    if (info.localExists) exists.push(tr('library.m119'));
    if (info.remoteExists) exists.push(tr('library.m120'));
    rows.push([tr('library.m121'), exists.length ? exists.join(listSep()) : tr('library.m115')]);
    return '<div class="kv-list">' + rows.map(function (row) {
      return '<div class="kv-row"><span>' + row[0] + '</span><b class="mono">' + row[1] + '</b></div>';
    }).join('') + '</div>' +
      '<div class="row" style="margin-top:10px"><button class="btn btn-sm" data-action="lib-original-upload" data-id="' + esc(info.trackId) + '">' + icon('upload') + (info.originalKept ? tr('library.m122') : tr('library.m123')) + '</button>' +
      (info.originalKept ? '<button class="btn btn-sm btn-danger" data-action="lib-original-remove" data-id="' + esc(info.trackId) + '">' + icon('trash') + tr('library.m124') + '</button>' : '') + '</div>';
  }


  /* ---------- 导入 ---------- */

  function importTabBar() {
    var tabs = [
      ['incoming', tr('import.m020')],
      ['jobs', tr('import.m037')]
    ];
    return '<div class="settings-tabs import-tabs">' + tabs.map(function (t) {
      return '<button class="settings-tab' + (ui.importTab === t[0] ? ' active' : '') + '" data-action="set-import-tab" data-tab="' + t[0] + '">' + t[1] + '</button>';
    }).join('') + '</div>';
  }

  function renderImport() {
    var jobs = state.incoming.filter(function (f) { return f.jobId; });
    var jobIDs = {};
    jobs.forEach(function (f) { jobIDs[f.jobId] = true; });
    Object.keys(ui.importSelected).forEach(function (id) { if (!jobIDs[id]) delete ui.importSelected[id]; });
    var filePaths = {};
    state.incomingFiles.forEach(function (f) { filePaths[f.path] = true; });
    Object.keys(ui.incomingSelected).forEach(function (id) { if (!filePaths[id]) delete ui.incomingSelected[id]; });

    var jobsPage = pageData('importJobs', state.incoming);
    var rows = jobsPage.items.map(function (f, local) {
      var i = jobsPage.info.start + local;
      var sel = !!ui.importSelected[f.jobId];
      var badge = f.status === 'done' ? '<span class="badge badge-ok">' + tr('import.m001') + '</span>' :
        f.status === 'failed' ? '<span class="badge badge-danger">' + tr('import.m002') + '</span>' :
        f.status === 'paused' ? '<span class="badge badge-warn">' + tr('import.m053') + '</span>' :
        f.status === 'transcoding' ? '<span class="badge badge-warn">' + tr('import.m003') + '</span>' : '<span class="badge badge-dim">' + tr('import.m004') + '</span>';
      var pct = fmtPct(f.progress);
      var cell = f.status === 'transcoding'
        ? '<div style="display:flex;flex-direction:column;gap:4px;min-width:80px"><div class="bar"><i style="width:' + pct + '%"></i></div><span class="dim" style="font-size:11px">' + tr('import.m005') + ' ' + pct + '%</span></div>'
        : badge;
      var note = f.error ? esc(localizeServerText(f.error)) : (f.status === 'done' ? tr('import.m006') + ' ' + (Number(f.bitrate) || state.settings.bitrate) + ' kbps AAC' : f.status === 'transcoding' ? tr('import.m007') : f.status === 'paused' ? tr('import.m054') : tr('import.m008'));
      note = (f.queueNo ? '<span class="mono">#' + f.queueNo + '</span> ' : '') + note;
      var ops = f.status === 'failed' ? '<button class="btn btn-sm" data-action="import-retry" data-idx="' + i + '">' + tr('import.m009') + '</button>' : '';
      return '<div class="import-row' + (sel ? ' selected' : '') + '" data-sel-key="jobs" data-sel-id="' + esc(f.jobId) + '" data-sel-index="' + i + '" role="option" aria-selected="' + (sel ? 'true' : 'false') + '">' +
        '<label class="sel-box"><input type="checkbox" data-sel-check="jobs" data-sel-id="' + esc(f.jobId) + '"' + (sel ? ' checked' : '') + ' aria-label="' + tr('select.m001') + '"></label>' +
        '<div class="fname"><b>' + esc(f.name) + '</b><span>' + note + '</span></div>' +
        '<div class="fsize num">' + fmtSize(f.size) + '</div>' +
        '<div class="fstatus">' + cell + '</div>' +
        '<div class="fops">' + ops + '</div></div>';
    }).join('');

    var incomingPage = pageData('importIncoming', state.incomingFiles);
    var incomingRows = incomingPage.items.map(function (f, local) {
      var i = incomingPage.info.start + local;
      var sel = !!ui.incomingSelected[f.path];
      var sub = f.path && f.path !== f.name ? '<span>' + esc(f.path) + '</span>' : '';
      return '<div class="import-row' + (sel ? ' selected' : '') + '" data-sel-key="incoming" data-sel-id="' + esc(f.path) + '" data-sel-index="' + i + '" role="option" aria-selected="' + (sel ? 'true' : 'false') + '">' +
        '<label class="sel-box"><input type="checkbox" data-sel-check="incoming" data-sel-id="' + esc(f.path) + '"' + (sel ? ' checked' : '') + ' aria-label="' + tr('select.m001') + '"></label>' +
        '<div class="fname"><b>' + esc(f.name) + '</b>' + sub + '</div>' +
        '<div class="fsize num">' + fmtSize(f.size) + '</div>' +
        '<div class="fstatus"><span class="badge badge-dim">' + tr('import.m008') + '</span></div>' +
        '<div class="fops"></div></div>';
    }).join('');

    var panel = '';
    if (ui.importTab === 'incoming') {
      panel = '<div class="card" style="overflow:hidden;margin-bottom:14px">' +
        '<div class="panel-head import-head"><div class="section-title" style="margin:0">' + tr('import.m020') + '</div>' +
        '<div class="panel-tools"><span class="dim panel-count" style="font-size:12px">' + state.incomingFiles.length + ' ' + tr('import.m021') + '</span>' +
        batchToggleHTML('incoming') +
        '<button class="btn btn-sm" data-action="import-upload">' + icon('upload') + tr('import.m012') + '</button>' +
        '<button class="btn btn-sm btn-primary" data-action="import-start">' + icon('play') + tr('import.m013') + '</button></div></div>' +
        batchHeadRowHTML('incoming', tr('select.m007')) +
        '<div id="import-incoming-list">' + (incomingRows || '<div class="empty">' + tr('import.m022') + '</div>') + '</div>' +
        pagerHTML('importIncoming', state.incomingFiles.length) +
        '</div>';
    } else {
      panel = '<div class="card" style="overflow:hidden">' +
        '<div class="panel-head import-head"><div class="section-title" style="margin:0">' + tr('import.m037') + '</div>' +
        '<div class="panel-tools">' +
        batchToggleHTML('jobs') +
        '<span class="dim panel-count" style="font-size:12px">' + state.incoming.length + ' ' + tr('import.m038') + '</span>' +
        '<button class="btn btn-sm" data-action="import-pause-all">' + icon('pause') + tr('import.m096') + '</button>' +
        '<button class="btn btn-sm" data-action="import-resume-all">' + icon('play') + tr('import.m097') + '</button>' +
        '<button class="btn btn-sm" data-action="import-clear-finished">' + icon('trash') + tr('import.m056') + '</button></div></div>' +
        batchHeadRowHTML('jobs', tr('select.m007')) +
        '<div id="import-list">' + (rows || '<div class="empty">' + tr('import.m039') + '</div>') + '</div>' +
        pagerHTML('importJobs', state.incoming.length) +
        '</div>';
    }

    var content =
      '<div class="page-head">' +
      '<div><h1>' + tr('import.m010') + '</h1><div class="sub">' + tr('import.m011') + '</div></div>' +
      '<div class="actions">' +
      '<button class="btn btn-sm" data-action="import-settings">' + icon('settings') + tr('settings.m168') + '</button>' +
      '<button class="btn btn-sm" data-action="import-refresh">' + icon('refresh') + tr('import.m036') + '</button>' +
      '</div></div>' +
      '<div class="notice" style="margin-bottom:14px">' + icon('folder') +
      '<div>' + tr('import.m014') + ' <span class="mono">data/incoming/</span>' + endMark() + tr('import.m015') + ' uuid' + commaSep() + tr('import.m016') + ' ' + state.settings.bitrate + 'kbps AAC ' + tr('import.m017') + ' 4 ' + tr('import.m018') + ' fMP4 ' + tr('import.m019') + '</div></div>' +
      importTabBar() +
      '<div class="tab-panel' + (ui.importTabAnim ? ' tab-enter' : '') + '">' + panel + '</div>' +
      '<p class="hint" style="margin-top:12px">' + tr('import.m023') + (state.settings.keepOriginal ? tr('import.m024') + ' ' + esc(storageLabel(storageById(state.settings.keepOriginalStorage))) : tr('import.m025')) + endMark() + '</p>' +
      batchbarSlot(ui.importTab === 'incoming' ? 'incoming' : 'jobs');
    adminShell('import', content);
    ui.importTabAnim = false;
  }

  function renderImportSelection() {
    if (routeName() === 'admin/import') syncSelectionUI(ui.importTab === 'incoming' ? 'incoming' : 'jobs');
  }

  /* ---------- 设置 ---------- */

  function settingsTabBar() {
    var tabs = [
      ['appearance', tr('settings.m001')],
      ['transcode', tr('settings.m003')],
      ['lowMemory', tr('settings.m266')],
      ['account', tr('settings.m005')],
      ['about', tr('settings.m006')]
    ];
    return '<div class="settings-tabs">' + tabs.map(function (t) {
      return '<button class="settings-tab' + (ui.settingsTab === t[0] ? ' active' : '') + '" data-action="set-settings-tab" data-tab="' + t[0] + '">' + t[1] + '</button>';
    }).join('') + '</div>';
  }

  function bgRow(scheme, slot, label) {
    var a = state.settings.appearance[scheme];
    var v = a[slot] || '';
    return '<div class="bg-row">' +
      '<div class="bg-thumb" style="background-image:' + (v ? cssUrlAttr(v) : (slot === 'playBg' ? cssUrlAttr('assets/bg.webp') : 'none')) + '"></div>' +
      '<div class="info"><b>' + label + '</b><span>' + (v ? tr('settings.m007') : tr('settings.m008')) + '</span></div>' +
      '<div class="set-actions"><button class="btn btn-sm" data-action="bg-open" data-scheme="' + scheme + '" data-slot="' + slot + '">' + tr('settings.m009') + '</button><button class="btn btn-sm btn-ghost" data-action="bg-reset" data-scheme="' + scheme + '" data-slot="' + slot + '">' + tr('settings.m010') + '</button></div>' +
      '</div>';
  }

  function schemePanel(scheme, label) {
    var a = state.settings.appearance[scheme];
    return '<div class="scheme-panel">' +
      '<h4>' + label + '</h4>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m011') + '</b><span>' + tr('settings.m012') + '</span></div><div class="color-row"><input type="color" value="' + esc(a.accent) + '" data-setting="appearance.' + scheme + '.accent"><span class="dim" style="font-size:12px">' + esc(a.accent) + '</span></div></div>' +
      bgRow(scheme, 'playBg', tr('settings.m013')) +
      bgRow(scheme, 'adminBg', tr('settings.m014')) +
      '</div>';
  }

  function dockPreviewHTML() {
    var d = state.settings.dock;
    var buttons = '<span class="dock-btn">' + icon('history') + '</span><span class="dock-btn">' + icon('settings') + '</span><span class="dock-btn">' + icon('help') + '</span>' + (state.settings.showAdmin ? '<span class="dock-btn">' + icon('user') + '</span>' : '');
    function scene(name, label) {
      var v = d[name];
      var offset = name === 'hidden' ? d.hidden.offsetY : 0;
      return '<div class="dp-scene dp-scene-' + name + (ui.dockEditState === name ? ' selected' : '') + '" data-dp-scene="' + name + '" style="--dp-bg:rgba(10,12,18,' + v.bgAlpha + ');--dp-alpha:' + v.alpha + ';--dp-scale:' + v.scale + ';--dp-offset:' + offset + 'px">' +
        '<span class="dp-tag">' + label + '</span>' +
        '<div class="dp-label">' + esc(state.brand) + '</div>' +
        '<div class="dp-play">' + icon('play') + '</div>' +
        '<div class="dp-dock"><div class="play-dock">' +
        buttons +
        '</div></div></div>';
    }
    return '<div class="dock-preview" data-dock-preview>' +
      scene('active', tr('settings.m184')) +
      scene('hidden', tr('settings.m185')) +
      '</div>';
  }

  function syncDockPreview() {
    var d = state.settings.dock;
    $$('[data-dp-scene]').forEach(function (el) {
      var v = d[el.getAttribute('data-dp-scene')];
      if (!v) return;
      el.style.setProperty('--dp-bg', 'rgba(10,12,18,' + v.bgAlpha + ')');
      el.style.setProperty('--dp-alpha', String(v.alpha));
      el.style.setProperty('--dp-scale', String(v.scale));
      el.style.setProperty('--dp-offset', (el.getAttribute('data-dp-scene') === 'hidden' ? v.offsetY : 0) + 'px');
    });
  }

  function dockStateFieldsInner(name) {
    var active = name === 'active';
    var v = state.settings.dock[name];
    var prefix = 's-dock-' + name + '-';
    var bgLabel = active ? tr('settings.m060') : tr('settings.m171');
    var alphaLabel = active ? tr('settings.m061') : tr('settings.m172');
    var scaleLabel = active ? tr('settings.m170') : tr('settings.m173');
    return '<div class="field"><label for="' + prefix + 'bg">' + bgLabel + '</label><div class="range-row"><input id="' + prefix + 'bg" type="range" min="0.1" max="0.95" step="0.01" value="' + v.bgAlpha + '" data-setting="dock.' + name + '.bgAlpha"><span class="range-val" id="' + prefix + 'bg-val">' + Math.round(v.bgAlpha * 100) + '%</span></div></div>' +
      '<div class="field"><label for="' + prefix + 'alpha">' + alphaLabel + '</label><div class="range-row"><input id="' + prefix + 'alpha" type="range" min="0.1" max="1" step="0.01" value="' + v.alpha + '" data-setting="dock.' + name + '.alpha"><span class="range-val" id="' + prefix + 'alpha-val">' + Math.round(v.alpha * 100) + '%</span></div></div>' +
      '<div class="field"><label for="' + prefix + 'scale">' + scaleLabel + '</label><div class="range-row"><input id="' + prefix + 'scale" type="range" min="' + (active ? '0.7' : '0.6') + '" max="' + (active ? '1.1' : '1') + '" step="0.01" value="' + v.scale + '" data-setting="dock.' + name + '.scale"><span class="range-val" id="' + prefix + 'scale-val">' + Math.round(v.scale * 100) + '%</span></div>' + (active ? '' : '<p class="hint">' + tr('settings.m174') + '</p>') + '</div>';
  }

  function dockStateFieldsHTML(name) {
    return '<div id="dock-state-fields">' + dockStateFieldsInner(name) + '</div>';
  }

  function bilingualLabel(key, en) {
    var label = tr(key);
    var lang = window.TMR_I18N && window.TMR_I18N.currentLang ? window.TMR_I18N.currentLang() : DEFAULT_LANG;
    return lang === 'en' ? label : label + ' / ' + en;
  }

  function artworkBlock() {
    var value = state.settings.appearance.artwork || '';
    return '<div class="set-block"><h3>' + icon('image') + tr('settings.m255') + '</h3>' +
      '<p class="desc">' + tr('settings.m256') + '</p>' +
      '<div class="favicon-slot">' +
      '<div class="favicon-preview artwork-preview' + (value ? '' : ' favicon-empty') + '" id="artwork-preview">' + (value ? '<img src="' + esc(value) + '" alt="">' : icon('image')) + '</div>' +
      '<div class="field grow"><label for="artwork-file">' + tr('settings.m257') + '</label>' +
      '<input class="input" id="artwork-file" type="file" accept=".png,.jpg,.jpeg,image/png,image/jpeg">' +
      '<span class="hint">' + tr('settings.m258') + '</span></div>' +
      '<button class="btn btn-sm" data-action="artwork-clear"' + (value ? '' : ' disabled') + '>' + tr('settings.m240') + '</button>' +
      '</div>' +
      '<div class="set-actions"><button class="btn btn-sm btn-primary" data-action="artwork-save">' + tr('settings.m259') + '</button></div>' +
      '</div>';
  }

  function faviconSlotHTML(size, key, label) {
    var f = state.settings.appearance.favicon || {};
    var value = f[key] || '';
    return '<div class="favicon-slot">' +
      '<div class="favicon-preview' + (value ? '' : ' favicon-empty') + '" id="favicon-preview-' + size + '">' +
      (value ? '<img src="' + esc(value) + '" alt="">' : icon('image')) + '</div>' +
      '<div class="field grow"><label for="favicon-' + size + '">' + label + '</label>' +
      '<input class="input" id="favicon-' + size + '" type="file" accept=".png,.ico,image/png,image/x-icon">' +
      '<span class="hint">' + tr('settings.m246') + '</span></div>' +
      '<button class="btn btn-sm" data-action="favicon-clear" data-slot="' + key + '"' + (value ? '' : ' disabled') + '>' + tr('settings.m240') + '</button>' +
      '</div>';
  }

  function faviconBlock() {
    return '<div class="set-block"><h3>' + icon('image') + tr('settings.m234') + '</h3>' +
      '<p class="desc">' + tr('settings.m235') + '</p>' +
      '<div class="favicon-grid">' +
      faviconSlotHTML('64', 'icon64', tr('settings.m236')) +
      faviconSlotHTML('128', 'icon128', tr('settings.m237')) +
      faviconSlotHTML('300', 'icon300', tr('settings.m238')) +
      '</div>' +
      '<div class="set-actions"><button class="btn btn-sm" data-action="favicon-reset">' + tr('settings.m241') + '</button><button class="btn btn-sm btn-primary" data-action="favicon-save">' + tr('settings.m242') + '</button></div>' +
      '</div>';
  }

  function appearanceSection() {
    var ap = state.settings.appearance;
    var brandName = state.brand || DEFAULT_BRAND;
    var languageDesc = tr('settings.m043', { brand: brandName });
    var f = ap.font;
    var src = f.source;
    var fontControls = '';
    if (src === 'system') {
      fontControls = '<p class="hint">' + tr('settings.m015') + '</p>';
    } else if (src === 'local') {
      fontControls =
        '<div class="set-inline">' +
        '<div class="field"><label for="font-file">' + tr('settings.m016') + '</label><input class="input" id="font-file" type="file" accept=".woff2,.woff,.ttf,.otf"></div>' +
        '<div class="field"><label for="font-family-local">' + tr('settings.m017') + '</label><input class="input" id="font-family-local" value="' + esc(f.family) + '"></div>' +
        '</div>' +
        '<p class="hint">' + (f.fileName ? tr('settings.m018') + esc(f.fileName) : tr('settings.m019') + ' ' + ['woff2', 'woff', 'ttf', 'otf'].join(listSep()) + commaSep() + tr('settings.m020') + ' 5MB' + tr('settings.m021')) + '</p>';
    } else {
      fontControls =
        '<div class="set-inline">' +
        '<div class="field"><label for="font-url">' + tr('settings.m022') + ' URL</label><input class="input" id="font-url" value="' + esc(f.url) + '" placeholder="CSS ' + tr('settings.m023') + '"></div>' +
        '<div class="field"><label for="font-family-url">' + tr('settings.m024') + '</label><input class="input" id="font-family-url" value="' + esc(f.family) + '"></div>' +
        '</div>' +
        '<div class="seg">' +
        '<button class="seg-btn' + (src === 'url' ? ' active' : '') + '" data-action="font-delivery" data-mode="url">' + tr('settings.m025') + ' URL</button>' +
        '<button class="seg-btn' + (src === 'mirror' ? ' active' : '') + '" data-action="font-delivery" data-mode="mirror">' + tr('settings.m026') + '</button>' +
        '</div>' +
        '<p class="hint">' + tr('settings.m027') + (isEnglish() ? ' ' : ' Go ') + tr('settings.m028') + '</p>';
    }
    return '<div class="card settings-section">' +
      '<div class="set-block"><h3>' + icon('globe') + bilingualLabel('settings.m041', 'Language') + '</h3>' +
      '<div class="set-field"><div class="info"><b>' + bilingualLabel('settings.m042', 'Display Language') + '</b><span>' + esc(languageDesc) + '</span></div>' +
      '<select class="select" style="max-width:240px" data-setting="language"><option value="zh-CN"' + (state.settings.language === 'zh-CN' ? ' selected' : '') + '>' + tr('settings.m044') + '</option><option value="en"' + (state.settings.language === 'en' ? ' selected' : '') + '>English</option></select>' +
      '</div></div>' +
      '<div class="set-block"><h3>' + icon('type') + tr('settings.m029') + '</h3>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m030') + '</b><span>' + tr('settings.m031') + '</span></div><input class="input" style="max-width:300px" value="' + esc(state.brand) + '" data-brand></div>' +
      '</div>' +
      '<div class="set-block"><h3>' + icon('help') + tr('settings.m032') + '</h3>' +
      '<div class="field"><label for="s-about">' + tr('settings.m033') + '</label><textarea class="input" id="s-about" rows="8" data-setting="aboutMarkdown">' + esc(state.settings.aboutMarkdown) + '</textarea><span class="hint">' + tr('settings.m034') + ' Markdown' + commaSep() + tr('settings.m035') + '</span></div>' +
      '</div>' +
      '<div class="set-block"><h3>' + icon('monitor') + tr('settings.m036') + '</h3>' +
      '<div class="seg">' +
      '<button class="seg-btn' + (ap.mode === 'dark' ? ' active' : '') + '" data-action="appearance-mode" data-mode="dark">' + tr('settings.m037') + '</button>' +
      '<button class="seg-btn' + (ap.mode === 'light' ? ' active' : '') + '" data-action="appearance-mode" data-mode="light">' + tr('settings.m038') + '</button>' +
      '<button class="seg-btn' + (ap.mode === 'system' ? ' active' : '') + '" data-action="appearance-mode" data-mode="system">' + tr('settings.m039') + '</button>' +
      '</div><p class="desc">' + tr('settings.m040') + '</p>' +
      '</div>' +
      '<div class="set-block"><h3>' + icon('image') + tr('settings.m046') + '</h3>' + schemePanel('dark', tr('settings.m047')) + '</div>' +
      '<div class="set-block"><h3>' + icon('image') + tr('settings.m048') + '</h3>' + schemePanel('light', tr('settings.m049')) + '</div>' +
      artworkBlock() +
      faviconBlock() +
      '<div class="set-block"><h3>' + icon('type') + tr('settings.m050') + '</h3>' +
      '<div class="seg">' +
      '<button class="seg-btn' + (src !== 'local' && src !== 'system' ? ' active' : '') + '" data-action="font-source" data-source="url">URL</button>' +
      '<button class="seg-btn' + (src === 'local' ? ' active' : '') + '" data-action="font-source" data-source="local">' + tr('settings.m051') + '</button>' +
      '<button class="seg-btn' + (src === 'system' ? ' active' : '') + '" data-action="font-source" data-source="system">' + tr('settings.m052') + '</button>' +
      '</div>' +
      fontControls +
      '<div class="font-preview" style="font-family:var(--font-family)">' + esc(state.brand) + ' ' + tr('settings.m053') + ' Aa 0123</div>' +
      '<div class="set-actions"><span id="font-status" class="font-status"></span><span class="grow"></span><button class="btn btn-sm" data-action="reset-font">' + tr('settings.m054') + '</button><button class="btn btn-sm btn-primary" data-action="apply-font">' + tr('settings.m055') + '</button></div>' +
      '</div>' +
      '<div class="set-block"><h3>' + icon('layers') + tr('settings.m056') + '</h3>' +
      dockPreviewHTML() +
      '<p class="hint">' + tr('settings.m057') + '</p>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m058') + '</b><span>' + tr('settings.m059') + '</span></div><label class="switch"><input type="checkbox" data-setting="dock.alwaysActive"' + (state.settings.dock.alwaysActive ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m177') + '</b><span>' + tr('settings.m178') + '</span></div><label class="switch"><input type="checkbox" data-setting="showAdmin"' + (state.settings.showAdmin ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '<div class="seg dock-state-seg">' +
      '<button class="seg-btn' + (ui.dockEditState === 'active' ? ' active' : '') + '" data-action="dock-state-edit" data-mode="active">' + tr('settings.m184') + '</button>' +
      '<button class="seg-btn' + (ui.dockEditState === 'hidden' ? ' active' : '') + '" data-action="dock-state-edit" data-mode="hidden">' + tr('settings.m185') + '</button>' +
      '</div>' +
      '<p class="hint">' + tr('settings.m187') + '</p>' +
      dockStateFieldsHTML(ui.dockEditState) +
      '</div>' +
      '<div class="set-block"><h3>' + icon('monitor') + tr('settings.m186') + '</h3>' +
      '<div class="field"><label for="s-idle-wake">' + tr('settings.m175') + '</label><div class="range-row"><input id="s-idle-wake" type="range" min="100" max="2000" step="50" value="' + state.settings.idleWakePx + '" data-setting="idleWakePx"><span class="range-val" id="s-idle-wake-val">' + state.settings.idleWakePx + ' px</span></div><span class="hint">' + tr('settings.m176') + '</span></div>' +
      '</div>' +
      '<div class="set-block"><h3>' + icon('refresh') + tr('settings.m062') + '</h3>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m063') + '</b><span>' + tr('settings.m064') + '</span></div><label class="switch"><input type="checkbox" data-setting="motion"' + (state.settings.motion !== false ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '</div>' +
      '</div>';
  }

  function cacheSliderInner(s) {
    var extended = !!s.cacheExtended;
    var max = extended ? 3600 : 600;
    var value = Math.min(Number(s.cacheSeconds) || 180, max);
    return '<div class="field"><label for="s-cache">' + tr('settings.m075') + '</label><div class="range-row"><input id="s-cache" type="range" min="60" max="' + max + '" step="60" value="' + value + '" data-setting="cacheSeconds"><span class="range-val" id="s-cache-val">' + value + ' ' + tr('settings.m076') + '</span></div><span class="hint">' + tr(extended ? 'settings.m214' : 'settings.m215') + '</span></div>';
  }

  function playSettingsBlocks() {
    var s = state.settings;
    return '<div class="set-block"><h3>' + icon('music') + tr('settings.m065') + '</h3>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m066') + '</b><span>' + tr('settings.m067') + '</span></div>' +
      '<select class="select" style="max-width:240px" data-setting="displayOrder">' +
      '<option value="stacked"' + (s.displayOrder === 'stacked' ? ' selected' : '') + '>' + tr('settings.m068') + '</option>' +
      '<option value="artist-title"' + (s.displayOrder === 'artist-title' ? ' selected' : '') + '>' + tr('settings.m069') + ' - ' + tr('settings.m070') + '</option>' +
      '<option value="title-artist"' + (s.displayOrder === 'title-artist' ? ' selected' : '') + '>' + tr('settings.m071') + ' - ' + tr('settings.m072') + '</option>' +
      '<option value="title-only"' + (s.displayOrder === 'title-only' ? ' selected' : '') + '>' + tr('settings.m073') + '</option>' +
      '</select></div>' +
      '</div>' +
      '<div class="set-block"><h3>' + icon('radio') + tr('settings.m074') + '</h3>' +
      '<div id="s-cache-fields">' + cacheSliderInner(s) + '</div>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m212') + '</b><span>' + tr('settings.m213') + '</span></div><label class="switch"><input type="checkbox" data-setting="cacheExtended"' + (s.cacheExtended ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '<div class="field"><label>' + tr('settings.m080') + '</label><div class="seg">' +
      '<button class="seg-btn' + (s.cacheMode !== 'immediate' ? ' active' : '') + '" data-action="cache-mode-setting" data-mode="deferred">' + tr('settings.m081') + '</button>' +
      '<button class="seg-btn' + (s.cacheMode === 'immediate' ? ' active' : '') + '" data-action="cache-mode-setting" data-mode="immediate">' + tr('settings.m082') + '</button>' +
      '</div><p class="hint">' + tr('settings.m083') + '</p></div>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m084') + '</b><span>' + tr('settings.m085') + '</span></div><label class="switch"><input type="checkbox" data-setting="playPasswordOn"' + (s.playPasswordOn ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '<div class="field"><label for="s-playpw">' + tr('settings.m086') + '</label><input class="input" id="s-playpw" type="password" autocomplete="new-password" data-setting="playPassword"></div>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m087') + '</b><span>' + tr('settings.m088') + '</span></div><label class="switch"><input type="checkbox" data-setting="autoShuffle"' + (s.autoShuffle ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '<div class="set-field"><div class="info"><b>' + tr('queue.resetOnChange') + '</b><span>' + tr('queue.resetOnChangeHint') + '</span></div><label class="switch"><input type="checkbox" data-setting="shuffleResetOnQueueChange"' + (s.shuffleResetOnQueueChange !== false ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '<div class="field"><label for="s-shuffle-after">' + tr('queue.shuffleAfter') + '</label><input class="input" id="s-shuffle-after" type="number" min="0" max="9999" value="' + (Number(s.shuffleAfter) || 0) + '" data-setting="shuffleAfter"><span class="hint">' + tr('queue.shuffleAfterHint') + '</span></div>' +
      '<div class="set-actions"><button class="btn btn-sm" data-action="queue-reset-shuffle">' + icon('refresh') + tr('queue.resetProgress') + '</button></div>' +
      '</div>';
  }

  function playSection() {
    return '<div class="card settings-section">' + playSettingsBlocks() + '</div>';
  }

  function openQueueSettings(keepCacheSnapshot) {
    if (!keepCacheSnapshot) {
      ui.queueCacheOriginal = { seconds: state.settings.cacheSeconds, extended: !!state.settings.cacheExtended };
      ui.queueSettingsSnapshot = JSON.parse(JSON.stringify(state.settings));
    }
    openModal(
      modalHead(tr('queue.m050'), tr('queue.m051')) +
      '<div class="modal-body">' + playSettingsBlocks() + '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-primary" data-action="queue-settings-save">' + tr('library.m146') + '</button></div>',
      true,
      { draft: true }
    );
    var modal = $('#veil-root .modal');
    if (modal) {
      modal._tmrOnDiscard = function () {
        if (ui.queueSettingsSnapshot) {
          state.settings = ui.queueSettingsSnapshot;
          applyAppearance();
          if (routeName() === 'admin/queue') renderQueue();
          else if (routeName() === 'admin/settings') renderSettings();
        }
        ui.queueSettingsSnapshot = null;
      };
    }
  }

  function confirmLargeCache() {
    var seconds = Number(state.settings.cacheSeconds) || 180;
    if (seconds <= 300) return Promise.resolve(true);
    return new Promise(function (resolve) {
      confirmBox(tr('queue.m053'), tr('queue.m054'), tr('queue.m055'), false, function (ok) {
        resolve(!!ok);
      });
    });
  }

  async function saveQueueSettings() {
    clearTimeout(adminState.settingsTimer);
    if (!(await confirmLargeCache())) {
      var original = ui.queueCacheOriginal;
      if (original && typeof original === 'object') {
        state.settings.cacheSeconds = original.seconds;
        state.settings.cacheExtended = !!original.extended;
      } else {
        state.settings.cacheSeconds = original;
      }
      openQueueSettings();
      return;
    }
    var ok = await persistSettingsNow();
    if (!ok) return;
    closeModal();
    toast(tr('queue.m052'));
    if (routeName() === 'admin/queue') renderQueue();
  }

  function transcodeSettingsBlocks() {
    var s = state.settings;
    return '<div class="set-block"><h3>' + icon('music') + tr('settings.m089') + '</h3>' +
      '<div class="field"><label for="s-bitrate">' + tr('settings.m090') + '</label><select class="select" id="s-bitrate" data-setting="bitrate">' +
      [64, 96, 128, 160, 192, 256, 320].map(function (b) { return '<option value="' + b + '"' + (s.bitrate === b ? ' selected' : '') + '>' + b + ' kbps AAC</option>'; }).join('') +
      '</select><span class="hint">' + tr('settings.m091') + '</span></div>' +
      '</div>';
  }

  function sourceStoragePolicyBlock() {
    var s = state.settings;
    var opts = storageOptions().map(function (o) {
      return '<option value="' + o.id + '"' + (s.keepOriginalStorage === o.id ? ' selected' : '') + '>' + esc(o.label) + '</option>';
    }).join('');
    return '<div class="set-block"><h3>' + icon('music') + tr('storage.m001') + '</h3>' +
      '<p class="desc">' + tr('storage.m002') + '</p>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m092') + '</b><span>' + tr('settings.m093') + '</span></div><label class="switch"><input type="checkbox" data-setting="keepOriginal"' + (s.keepOriginal ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '<div class="field"><label for="s-keep-storage">' + tr('storage.m003') + '</label><select class="select" id="s-keep-storage" data-setting="keepOriginalStorage">' + opts + '</select><span class="hint">' + tr('storage.m004') + '</span></div>' +
      '</div>';
  }

  function transcodeSection() {
    return '<div class="card settings-section">' + transcodeSettingsBlocks() + '</div>';
  }

  function lowMemorySection() {
    var s = state.settings;
    var lm = s.lowMemory || {};
    var active = !!(state.lowMemory && state.lowMemory.active);
    var locked = active ? ' disabled' : '';
    function row(key, title, desc, timing) {
      return '<div class="set-field"><div class="info"><b>' + tr(title) + '</b><span>' + tr(desc) + '</span>' +
        (timing ? '<span class="hint">' + tr(timing) + '</span>' : '') + '</div>' +
        '<label class="switch"><input type="checkbox" data-setting="lowMemory.' + key + '"' + (lm[key] ? ' checked' : '') + locked + '><span class="track"></span></label></div>';
    }
    return '<div class="card settings-section">' +
      '<div class="set-block"><h3>' + icon('server') + tr('settings.m266') + '</h3>' +
      (active ? '<p class="desc">' + tr('settings.m267') + '</p>' : '') +
      row('sequentialImport', 'settings.m268', 'settings.m269', '') +
      row('weakPasswordHash', 'settings.m270', 'settings.m271', 'settings.m274') +
      row('limitGoMemory', 'settings.m272', 'settings.m273', 'settings.m274') +
      row('ffmpegSingleThread', 'settings.m275', 'settings.m276', 'settings.m277') +
      row('serialUploads', 'settings.m278', 'settings.m279', 'settings.m280') +
      row('compactSqlite', 'settings.m281', 'settings.m282', 'settings.m274') +
      '</div></div>';
  }

  function storageTypeLabel(type) {
    if (type === 'local') return tr('settings.m096');
    if (type === 'r2') return 'Cloudflare R2';
    if (type === 'webdav') return 'WebDAV';
    return 'S3 ' + tr('settings.m097');
  }

  function storageListBlock() {
    var rows = state.settings.storages.map(function (s) {
      var builtin = s.builtin || s.type === 'local';
      var actions = '';
      if (!builtin) {
        actions += '<button class="btn btn-sm" data-action="storage-test" data-id="' + esc(s.id) + '">' + tr('settings.m100') + '</button>' +
          '<button class="btn btn-sm btn-ghost" data-action="storage-edit" data-id="' + esc(s.id) + '">' + tr('settings.m102') + '</button>' +
          '<button class="btn btn-sm btn-danger" data-action="storage-delete" data-id="' + esc(s.id) + '">' + tr('settings.m103') + '</button>';
      }
      return '<div class="storage-row">' +
        '<div class="storage-ic">' + icon(builtin ? 'monitor' : 'server') + '</div>' +
        '<div class="grow"><b>' + esc(builtin ? tr('settings.m098') : storageLabel(s)) + '</b><span>' + esc(s.id) + ' / ' + esc(storageTypeLabel(s.type)) + '</span></div>' +
        '<div class="set-actions">' + (builtin ? '<span class="badge badge-dim">' + tr('settings.m099') + '</span>' : '') + actions + '</div>' +
        '</div>';
    }).join('');
    return '<div class="set-block"><h3>' + icon('server') + tr('storage.m005') + '</h3>' +
      '<p class="desc">' + tr('storage.m006') + '</p>' +
      '<div class="storage-list">' + rows + '</div>' +
      '<div class="set-actions"><button class="btn btn-sm btn-primary" data-action="storage-add">' + icon('plus') + tr('settings.m107') + '</button></div>' +
      '</div>';
  }

  function transferActionButtonsHTML(summary, paused) {
    var failed = summary.failed || 0;
    var done = summary.done || 0;
    return '<button class="btn btn-sm' + (paused ? ' btn-primary' : '') + '" data-action="transfer-pause-toggle">' + icon(paused ? 'play' : 'pause') + tr(paused ? 'storage.m042' : 'storage.m043') + '</button>' +
      batchToggleHTML('transfer') +
      (done ? '<button class="btn btn-sm" data-action="transfer-clear-done">' + tr('storage.m106') + '</button>' : '') +
      (failed ? '<button class="btn btn-sm" data-action="transfer-retry-all">' + tr('storage.m011') + '</button>' +
        '<button class="btn btn-sm btn-danger" data-action="transfer-clear-all">' + tr('storage.m012') + '</button>' : '');
  }

  function transferCenterBlock() {
    var summary = state.transfersSummary || {};
    return '<div class="set-block"><h3>' + icon('refresh') + tr('storage.m007') + '</h3>' +
      '<p class="desc">' + tr('storage.m008') + '</p>' +
      '<div class="set-actions" id="transfer-actions">' + transferActionButtonsHTML(summary, state.transfersPaused) + '</div>' +
      '<p class="hint" id="transfer-summary">' + storageTransferText(summary) + '</p>' +
      '<p class="hint" id="transfer-paused"' + (state.transfersPaused ? '' : ' style="display:none"') + '>' + tr('storage.m048') + '</p>' +
      batchHeadRowHTML('transfer', tr('select.m007')) +
      '<div class="transfer-list" id="transfer-list">' + transferRowsHTML(pageData('transfers', state.transfers || []).items) + '</div>' +
      '<div id="transfer-pager">' + pagerHTML('transfers', (state.transfers || []).length) + '</div>' +
      '</div>';
  }

  function storageTabBar() {
    var tabs = [
      ['files', tr('storage.m066')],
      ['transfers', tr('storage.m067')],
      ['cleanup', tr('storage.m068')],
      ['settings', tr('storage.m069')]
    ];
    return '<div class="settings-tabs">' + tabs.map(function (t) {
      return '<button class="settings-tab' + (ui.storageTab === t[0] ? ' active' : '') + '" data-action="set-storage-tab" data-tab="' + t[0] + '">' + t[1] + '</button>';
    }).join('') + '</div>';
  }

  function origSizeBytes(t) {
    var size = Number(t.originalSizeBytes) || 0;
    if (size <= 0) size = Math.round((Number(t.size) || 0) * 1048576);
    return size;
  }

  function originalColumns() {
    var c = state.settings.originalsColumns;
    if (!c || c.version !== 1) {
      c = { version: 1, fileName: true, artist: true, album: true, size: true, directory: false, addedAt: true };
      state.settings.originalsColumns = c;
    }
    return c;
  }

  function origStorageKey(t) {
    if (t.originalPath) return 'local';
    return t.originalStorage || 'local';
  }

  function origSortList(list) {
    var out = list.slice();
    var key = ui.origSort || 'added-desc';
    out.sort(function (a, b) {
      if (key === 'title' || key === 'title-desc') {
        var t = a.title.localeCompare(b.title, 'zh-CN');
        return key === 'title-desc' ? -t : t;
      }
      if (key === 'size' || key === 'size-desc') {
        var s = origSizeBytes(a) - origSizeBytes(b);
        return key === 'size-desc' ? -s : s;
      }
      if (key === 'directory' || key === 'directory-desc') {
        var d = String(a.dir || '').localeCompare(String(b.dir || ''), 'zh-CN');
        return key === 'directory-desc' ? -d : d;
      }
      var av = Number(a.addedAt) || 0, bv = Number(b.addedAt) || 0;
      return key === 'added-asc' ? av - bv : bv - av;
    });
    return out;
  }

  function originalsVisible() {
    var q = ui.origSearch.trim().toLowerCase();
    var list = state.tracks.filter(function (t) { return t.originalKept; });
    if (ui.origStorage) list = list.filter(function (t) { return origStorageKey(t) === ui.origStorage; });
    if (q) {
      list = list.filter(function (t) {
        return [t.title, t.artist, t.album, t.originalName, t.dir].some(function (v) {
          return String(v || '').toLowerCase().indexOf(q) >= 0;
        });
      });
    }
    return origSortList(list);
  }

  function origSortState(key) {
    var current = ui.origSort || 'added-desc';
    var pairs = {
      title: ['title', 'title-desc'],
      size: ['size', 'size-desc'],
      directory: ['directory', 'directory-desc'],
      addedAt: ['added-asc', 'added-desc']
    };
    var p = pairs[key] || [];
    if (current === p[0]) return { active: true, desc: false };
    if (current === p[1]) return { active: true, desc: true };
    return { active: false, desc: false };
  }

  function toggleOrigSort(key) {
    var current = ui.origSort || 'added-desc';
    var order = {
      title: ['title', 'title-desc'],
      size: ['size-desc', 'size'],
      directory: ['directory', 'directory-desc'],
      addedAt: ['added-desc', 'added-asc']
    };
    var p = order[key] || ['added-desc', 'added-asc'];
    ui.origSort = current === p[0] ? p[1] : p[0];
    refreshOriginalsRows();
  }

  function origGridStyle(cols) {
    var common = ['26px', 'minmax(180px,1fr)'];
    if (cols.size) common.push('110px');
    if (cols.directory) common.push('160px');
    if (cols.addedAt) common.push('110px');
    common.push('84px');
    return '--lib-cols:' + common.join(' ') + ';--lib-cols-batch:22px ' + common.join(' ') + ';';
  }

  function origHeadHTML(cols) {
    function origHead(key, label) {
      var st = origSortState(key);
      return '<button type="button" class="lib-col lib-sort' + (st.active ? ' sorted' : '') + '" data-action="orig-sort-col" data-key="' + key + '">' + label +
        '<span class="lib-sort-mark">' + (st.active ? (st.desc ? '↓' : '↑') : '') + '</span></button>';
    }
    return '<div class="tbl-head lib-thead">' +
      selectAllHeadHTML('orig') + '<span class="lib-head-icon"></span>' +
      origHead('title', tr('library.m016')) +
      (cols.size ? origHead('size', tr('storage.m072')) : '') +
      (cols.directory ? origHead('directory', tr('storage.m105')) : '') +
      (cols.addedAt ? origHead('addedAt', tr('storage.m074')) : '') +
      '<span class="ops-head">' + tr('library.m020') + '</span></div>';
  }

  function origRowHTML(t, idx, cols) {
    var sel = !!ui.origSelected[t.id];
    var lines = '';
    if (cols.artist && t.artist) lines += '<span class="line">' + esc(t.artist) + '</span>';
    if (cols.album && t.album) lines += '<span class="line">' + esc(t.album) + '</span>';
    if (cols.fileName && t.originalName) lines += '<span class="line dim">' + esc(t.originalName) + '</span>';
    if (ui.origSearch.trim()) lines += '<span class="line">' + tr('library.m158') + ' ' + esc(t.dir) + '</span>';
    var size = origSizeBytes(t) ? fmtSize(origSizeBytes(t) / 1048576) : '-';
    var meta = '';
    if (cols.size) meta += '<span>' + size + '</span>';
    if (cols.directory) meta += '<span>' + esc(t.dir || '-') + '</span>';
    if (cols.addedAt) meta += '<span>' + fmtAgo(t.addedAt) + '</span>';
    return '<div class="tbl-row lib-track-row' + (sel ? ' selected' : '') + '" data-sel-key="orig" data-sel-id="' + esc(t.id) + '" data-sel-index="' + idx + '" role="option" aria-selected="' + (sel ? 'true' : 'false') + '">' +
      '<label class="sel-box"><input type="checkbox" data-sel-check="orig" data-sel-id="' + esc(t.id) + '"' + (sel ? ' checked' : '') + ' aria-label="' + tr('select.m001') + '"></label>' +
      '<span class="lib-icon">' + icon('music') + '</span>' +
      '<div class="t-title"><b>' + esc(t.title) + '</b>' + lines + '</div>' +
      (cols.size ? '<span class="num">' + size + '</span>' : '') +
      (cols.directory ? '<span class="lib-dir" title="' + esc(t.dir || '') + '">' + esc(t.dir || '-') + '</span>' : '') +
      (cols.addedAt ? '<span class="num">' + fmtAgo(t.addedAt) + '</span>' : '') +
      '<div class="ops">' +
      '<button class="btn-icon" data-action="orig-move" data-id="' + esc(t.id) + '" title="' + tr('storage.m075') + '">' + icon('migrate') + '</button>' +
      '<button class="btn-icon warn" data-action="orig-remove" data-id="' + esc(t.id) + '" title="' + tr('storage.m076') + '">' + icon('trash') + '</button>' +
      '</div>' +
      '<div class="meta-mobile">' + meta + '</div>' +
      '</div>';
  }

  function originalsTableHTML() {
    var list = originalsVisible();
    if (!list.length) return '<div class="empty"><strong>' + tr('storage.m077') + '</strong>' + tr('storage.m078') + '</div>';
    var cols = originalColumns();
    var paged = pageData('originals', list);
    return '<div class="tbl lib-table" style="' + origGridStyle(cols) + '">' +
      origHeadHTML(cols) + '<div class="lib-tbody">' + paged.items.map(function (t, idx) { return origRowHTML(t, idx, cols); }).join('') + '</div></div>' +
      pagerHTML('originals', list.length);
  }

  function origStorageOptions() {
    var opts = [['', tr('storage.m104')], ['local', tr('storage.m017')]];
    state.settings.storages.forEach(function (st) {
      if (st.id !== 'local') opts.push([st.id, storageLabel(st)]);
    });
    return opts.map(function (o) {
      return '<option value="' + esc(o[0]) + '"' + (ui.origStorage === o[0] ? ' selected' : '') + '>' + esc(o[1]) + '</option>';
    }).join('');
  }

  function origSortOptions() {
    var opts = [
      ['added-desc', tr('storage.m074') + ' ↓'],
      ['added-asc', tr('storage.m074') + ' ↑'],
      ['title', tr('library.m016')],
      ['size-desc', tr('storage.m072') + ' ↓'],
      ['size', tr('storage.m072') + ' ↑'],
      ['directory', tr('storage.m105')],
      ['directory-desc', tr('storage.m105') + ' ↓']
    ];
    return opts.map(function (o) {
      return '<option value="' + o[0] + '"' + (ui.origSort === o[0] ? ' selected' : '') + '>' + o[1] + '</option>';
    }).join('');
  }

  function origFilesPanel() {
    var count = originalsVisible().length;
    return '<div class="card settings-section"><div class="panel-head lib-toolbar orig-toolbar">' +
      '<select class="select" id="orig-storage" style="max-width:180px">' + origStorageOptions() + '</select>' +
      '<div class="search grow" style="max-width:300px">' + icon('search') + '<input class="input" id="orig-search" placeholder="' + tr('storage.m070') + '" value="' + esc(ui.origSearch) + '"></div>' +
      '<div class="lib-toolbar-end"><select class="select" id="orig-sort" style="max-width:170px">' + origSortOptions() + '</select>' +
      batchToggleHTML('orig') +
      '<span class="dim" style="font-size:12.5px" id="orig-visible-count">' + tr('storage.m079', { n: count }) + '</span></div></div>' +
      '<div class="lib-list" id="orig-rows">' + originalsTableHTML() + '</div></div>';
  }

  function refreshOriginalsRows() {
    var box = $('#orig-rows');
    if (!box) { renderStoragePage(); return; }
    box.innerHTML = originalsTableHTML();
    var count = $('#orig-visible-count');
    if (count) count.textContent = tr('storage.m079', { n: originalsVisible().length });
    syncSelectionUI('orig');
  }

  function originalColumnToggle(key, label) {
    var cols = originalColumns();
    return '<div class="set-field"><div class="info"><b>' + label + '</b></div>' +
      '<label class="switch"><input type="checkbox" data-setting="originalsColumns.' + key + '"' + (cols[key] ? ' checked' : '') + '><span class="track"></span></label></div>';
  }

  function originalColumnsBlock() {
    return '<div class="set-block"><h3>' + icon('list') + tr('settings.m247') + '</h3>' +
      '<p class="desc">' + tr('settings.m248') + '</p>' +
      originalColumnToggle('fileName', tr('settings.m249')) +
      originalColumnToggle('artist', tr('settings.m250')) +
      originalColumnToggle('album', tr('settings.m251')) +
      originalColumnToggle('size', tr('settings.m252')) +
      originalColumnToggle('directory', tr('settings.m253')) +
      originalColumnToggle('addedAt', tr('settings.m254')) +
      '</div>';
  }

  function storageSettingsPanel() {
    return '<div class="card settings-section">' + originalColumnsBlock() + sourceStoragePolicyBlock() + storageListBlock() + '</div>';
  }

  function storageTransfersPanel() {
    return '<div class="card settings-section">' + transferCenterBlock() + '</div>';
  }

  function cleanupItems() {
    return adminState.cleanup || [];
  }

  function cleanupGroups(list) {
    var groups = {};
    (list || cleanupItems()).forEach(function (item) {
      var key = item.storageId || 'local';
      if (!groups[key]) groups[key] = [];
      groups[key].push(item);
    });
    return groups;
  }

  function cleanupPanelHTML() {
    var items = cleanupItems();
    if (!items.length) return '<p class="hint">' + tr('storage.m094') + '</p>';
    var paged = pageData('cleanup', items);
    var groups = cleanupGroups(paged.items);
    return Object.keys(groups).map(function (id) {
      var rows = groups[id].map(function (item) {
        var checked = !!ui.cleanupSelected[String(item.id)];
        return '<div class="ref-item transfer-row' + (checked ? ' selected' : '') + '" data-sel-key="cleanup" data-sel-id="' + item.id + '" role="option" aria-selected="' + (checked ? 'true' : 'false') + '">' +
          '<label class="sel-box"><input type="checkbox" data-sel-check="cleanup" data-sel-id="' + item.id + '"' + (checked ? ' checked' : '') + ' aria-label="' + tr('select.m001') + '"></label>' +
          '<div class="grow"><b>' + esc(item.title || item.trackId) + '</b>' +
          '<span style="display:block" class="dim">' + esc(item.objectKey || '-') + '</span>' +
          '<span class="transfer-error">' + esc(localizeServerText(item.lastError) || '') + '</span></div>' +
          '<div class="set-actions"><button class="btn btn-sm" data-action="cleanup-retry" data-id="' + item.id + '">' + tr('settings.m207') + '</button>' +
          '<button class="btn btn-sm btn-danger" data-action="cleanup-force" data-id="' + item.id + '">' + tr('settings.m208') + '</button></div></div>';
      }).join('');
      return '<div class="set-block"><h3>' + icon('server') + esc(storageName(id)) + '</h3>' + rows + '</div>';
    }).join('') + pagerHTML('cleanup', items.length);
  }

  function remoteCleanupPanel() {
    var items = cleanupItems();
    var failed = items.filter(function (item) { return item.lastError; }).length;
    return '<div class="card settings-section"><div class="set-block"><h3>' + icon('trash') + tr('storage.m068') + '</h3>' +
      '<p class="desc">' + tr('storage.m088') + '</p>' +
      '<p class="hint">' + tr('storage.m092', { n: items.length }) + ' / ' + tr('storage.m093', { n: failed }) + '</p>' +
      '<div class="set-actions">' +
      batchToggleHTML('cleanup') +
      '<button class="btn btn-sm" data-action="cleanup-retry-all"' + (items.length ? '' : ' disabled') + '>' + tr('storage.m090') + '</button>' +
      '</div>' + batchHeadRowHTML('cleanup', tr('select.m007')) + '<div class="transfer-list">' + cleanupPanelHTML() + '</div></div></div>';
  }

  function renderStoragePage() {
    var content = '<div class="page-head"><div><h1>' + tr('storage.m013') + '</h1><div class="sub">' + tr('storage.m014') + '</div></div></div>' +
      storageTabBar();
    var section = '';
    if (ui.storageTab === 'transfers') section = storageTransfersPanel();
    else if (ui.storageTab === 'cleanup') section = remoteCleanupPanel();
    else if (ui.storageTab === 'settings') section = storageSettingsPanel();
    else section = origFilesPanel();
    content += '<div class="tab-panel' + (ui.storageTabAnim ? ' tab-enter' : '') + '">' + section + '</div>' +
      batchbarSlot(ui.storageTab === 'transfers' ? 'transfer' : (ui.storageTab === 'cleanup' ? 'cleanup' : 'orig'));
    adminShell('storage', content);
    ui.storageTabAnim = false;
  }

  function openStorageModal(id) {
    ui.storageSetup = false;
    ui.setupStorageIndex = null;
    if (id) {
      var found = storageById(id);
      ui.storageEditId = found && !found.builtin ? found.id : null;
      ui.storageDraft = found && !found.builtin ? merge(found, {}) : storageDefaults('', '', 's3', false);
    } else {
      ui.storageEditId = null;
      ui.storageDraft = storageDefaults('', '', 's3', false);
    }
    renderStorageModal();
  }

  function renderStorageModal() {
    var s = ui.storageDraft || storageDefaults('', '', 's3', false);
    var isNew = !ui.storageEditId;
    var type = s.type || 's3';
    if (type === 'local') type = 's3';
    var s3 = type !== 'webdav';
    openModal(
      modalHead(isNew ? tr('settings.m114') : tr('settings.m115'), isNew ? 'id ' + tr('settings.m116') : 'id ' + tr('settings.m117') + ' ' + ui.storageEditId + endMark()) +
      '<div class="modal-body">' +
      '<div class="set-inline">' +
      '<div class="field"><label for="st-name">' + tr('settings.m118') + '</label><input class="input" id="st-name" value="' + esc(s.name) + '" placeholder="' + tr('settings.m119') + ' id"></div>' +
      '<div class="field"><label for="st-id">id</label><input class="input" id="st-id" value="' + esc(isNew ? s.id : ui.storageEditId) + '" ' + (isNew ? '' : 'readonly') + ' placeholder="' + tr('settings.m120') + '"></div>' +
      '</div>' +
      '<div class="field"><label for="st-type">' + tr('settings.m121') + '</label><select class="select" id="st-type"><option value="r2"' + (type === 'r2' ? ' selected' : '') + '>Cloudflare R2</option><option value="s3"' + (type === 's3' ? ' selected' : '') + '>S3 ' + tr('settings.m122') + '</option><option value="webdav"' + (type === 'webdav' ? ' selected' : '') + '>WebDAV</option></select></div>' +
      '<div class="storage-fields storage-fields-s3"' + (s3 ? '' : ' style="display:none"') + '>' +
      '<div class="field"><label for="st-endpoint">Endpoint</label><input class="input" id="st-endpoint" value="' + esc(s.endpoint) + '"></div>' +
      '<div class="set-inline"><div class="field"><label for="st-bucket">Bucket</label><input class="input" id="st-bucket" value="' + esc(s.bucket) + '"></div><div class="field"><label for="st-region">Region</label><input class="input" id="st-region" value="' + esc(s.region) + '" placeholder="R2 ' + tr('settings.m123') + ' auto"></div></div>' +
      '<div class="set-inline"><div class="field"><label for="st-ak">Access Key</label><input class="input" id="st-ak" value="' + esc(s.accessKey) + '"></div><div class="field"><label for="st-sk">Secret Key</label><input class="input" id="st-sk" type="password" value="' + esc(s.secretKey) + '" placeholder="' + (isNew ? '' : tr('storage.m041')) + '"></div></div>' +
      '</div>' +
      '<div class="storage-fields storage-fields-webdav"' + (s3 ? ' style="display:none"' : '') + '>' +
      '<div class="field"><label for="st-url">WebDAV URL</label><input class="input" id="st-url" value="' + esc(s.url) + '"><span class="hint">' + tr('storage.m065') + '</span></div>' +
      '<div class="set-inline"><div class="field"><label for="st-user">' + tr('settings.m124') + '</label><input class="input" id="st-user" value="' + esc(s.username) + '"></div><div class="field"><label for="st-pass">' + tr('settings.m125') + '</label><input class="input" id="st-pass" type="password" value="' + esc(s.password) + '" placeholder="' + (isNew ? '' : tr('storage.m041')) + '"></div></div>' +
      '</div>' +
      (isNew ? '' : '<div class="set-inline">' +
        (s.secretSet ? '<label><input type="checkbox" id="st-clear-secret"> ' + tr('settings.m218') + '</label>' : '') +
        (s.type === 'webdav' && s.secretSet ? '<label><input type="checkbox" id="st-clear-pass"> ' + tr('settings.m219') + '</label>' : '') +
        '</div>') +
      '<p class="hint" id="storage-error" style="color:var(--danger);min-height:16px"></p>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('settings.m126') + '</button>' +
      (ui.storageSetup ? '<button class="btn" data-action="setup-storage-test-draft">' + tr('auth.m078') + '</button>' : '<button class="btn" data-action="storage-test-draft">' + tr('auth.m078') + '</button>') +
      '<button class="btn btn-primary" data-action="storage-save">' + tr('settings.m127') + '</button></div>',
      true,
      { draft: true }
    );
  }

  function openSetupStorageModal(index) {
    var list = ui.setupStorages || [];
    ui.storageSetup = true;
    ui.setupStorageIndex = index == null ? null : index;
    ui.storageEditId = index == null ? null : list[index].id;
    ui.storageDraft = index == null ? storageDefaults('', '', 's3', false) : merge(list[index], {});
    renderStorageModal();
  }

  function readStorageForm(base) {
    var s = merge(base || {}, {});
    s.name = (($('#st-name') || {}).value || '').trim().slice(0, 40);
    var type = ($('#st-type') || {}).value || 's3';
    s.type = type === 'r2' ? 's3' : type;
    s.endpoint = (($('#st-endpoint') || {}).value || '').trim();
    s.bucket = (($('#st-bucket') || {}).value || '').trim();
    s.region = (($('#st-region') || {}).value || '').trim();
    s.accessKey = (($('#st-ak') || {}).value || '').trim();
    s.secretKey = ($('#st-sk') || {}).value || '';
    s.url = (($('#st-url') || {}).value || '').trim();
    s.username = (($('#st-user') || {}).value || '').trim();
    s.password = ($('#st-pass') || {}).value || '';
    return s;
  }

  function removeSetupStorage(index) {
    if (!ui.setupStorages || !ui.setupStorages[index]) return;
    var removed = ui.setupStorages[index];
    ui.setupStorages.splice(index, 1);
    if (ui.setupKeepStorage === removed.id) ui.setupKeepStorage = 'local';
    renderSetup();
  }

  async function testSetupStorage(index) {
    var storage = (ui.setupStorages || [])[index];
    if (!storage) return;
    try {
      await api('/api/setup/storage/test', { method: 'POST', body: { storage: storage } });
      toast(tr('auth.m079'));
    } catch (e) { notifyError(e); }
  }

  async function testSetupStorageDraft() {
    var id = (($('#st-id') || {}).value || '').trim();
    var storage = readStorageForm(storageDefaults(id, '', 's3', false));
    var err = $('#storage-error');
    var button = document.querySelector('[data-action="setup-storage-test-draft"]');
    if (button && button.disabled) return;
    var old = button ? button.textContent : '';
    if (button) {
      button.disabled = true;
      button.textContent = tr('settings.m203');
    }
    if (err) { err.style.color = 'var(--dim)'; err.textContent = tr('settings.m203'); }
    try {
      await api('/api/setup/storage/test', { method: 'POST', body: { storage: storage }, timeoutMs: 12000 });
      if (err) { err.style.color = 'var(--ok)'; err.textContent = tr('auth.m079'); }
    } catch (e) {
      if (err) { err.style.color = 'var(--danger)'; err.textContent = errorText(e); }
    } finally {
      if (button) {
        button.disabled = false;
        button.textContent = old;
      }
    }
  }

  function saveSetupStorage() {
    var isNew = !ui.storageEditId;
    var list = ui.storageSetup ? (ui.setupStorages || (ui.setupStorages = [])) : state.settings.storages;
    var id = (($('#st-id') || {}).value || '').trim();
    var err = $('#storage-error');
    if (isNew) {
      if (!/^[a-z][a-z0-9_]*$/.test(id) || id.length > 24) {
        if (err) err.textContent = 'id ' + tr('settings.m128');
        return;
      }
      if (storageByIdIn(list, id)) {
        if (err) err.textContent = 'id ' + tr('settings.m129');
        return;
      }
    } else {
      id = ui.storageEditId;
    }
    var existing = ui.storageSetup && ui.setupStorageIndex != null ? list[ui.setupStorageIndex] : storageById(id);
    var s = readStorageForm(isNew ? storageDefaults(id, '', 's3', false) : existing);
    s.id = id;
    if (isNew) list.push(s);
    else if (ui.storageSetup && ui.setupStorageIndex != null) list[ui.setupStorageIndex] = s;
    else if (!ui.storageSetup) {
      var existingIndex = state.settings.storages.findIndex(function (item) { return item.id === id; });
      if (existingIndex >= 0) state.settings.storages[existingIndex] = s;
    }
    if (ui.storageSetup) {
      ui.storageSetup = false;
      ui.setupStorageIndex = null;
      closeModal();
      renderSetup();
      toast(tr('auth.m080'));
      return;
    }
    save();
    closeModal();
    render();
    toast(isNew ? tr('settings.m130') : tr('settings.m131'));
  }



  function openListenersModal() {
    resetPage('listeners');
    renderListenersModal();
  }

  function renderListenersModal() {
    var listeners = sortedListeners();
    var paged = pageData('listeners', listeners);
    var rows = paged.items.map(function (l, local) { return listenerRow(l, paged.info.start + local); }).join('');
    openModal(modalHead(tr('settings.m181'), tr('settings.m182')) +
      '<div class="modal-body"><div class="listener-list">' + rows + '</div>' + pagerHTML('listeners', listeners.length) + '</div>');
  }


  function aboutSection() {
    var refs = [
      ['cheatsnake/airstation', 'https://github.com/cheatsnake/airstation', tr('settings.m150')],
      ['hls.js', 'https://github.com/video-dev/hls.js', tr('settings.m151') + ' HLS ' + tr('settings.m152')],
      ['SortableJS', 'https://github.com/SortableJS/Sortable', tr('settings.m153')],
      ['ffmpeg', 'https://ffmpeg.org/', tr('settings.m154')],
      ['modernc.org/sqlite', 'https://pkg.go.dev/modernc.org/sqlite', tr('settings.m155') + ' Go SQLite ' + tr('settings.m156')],
      ['minio-go', 'https://github.com/minio/minio-go', 'S3 ' + tr('settings.m157')],
      ['MiSans', 'https://hyperos.mi.com/font', tr('settings.m158')],
      ['Go', 'https://go.dev/', tr('settings.m159')],
      ['SQLite', 'https://sqlite.org/', tr('settings.m160')]
    ];
    return '<div class="card settings-section">' +
      '<div class="set-block about-hero">' +
      '<div class="about-brand"><span class="about-mark">' + icon('radio') + '</span><div><h2>' + esc(state.brand) + '</h2><p>' + tr('settings.m161') + ' ' + APP_VERSION + endMark() + '</p></div></div>' +
      '<div class="set-actions"><a class="btn btn-sm btn-primary" href="' + REPO_URL + '" target="_blank" rel="noopener">' + icon('external') + tr('settings.m162') + '</a><button class="btn btn-sm" data-action="copy-repo">' + tr('settings.m163') + '</button><a class="btn btn-sm btn-ghost" href="' + REPO_URL + '/issues" target="_blank" rel="noopener">' + tr('settings.m164') + '</a></div>' +
      '</div>' +
      '<div class="set-block"><h3>' + icon('server') + tr('settings.m165') + '</h3>' +
      '<div class="tech-chips"><span>Go</span><span>net/http</span><span>SQLite</span><span>ffmpeg 7.0+</span><span>hls.js</span><span>SortableJS</span></div>' +
      '</div>' +
      '<div class="set-block"><h3>' + icon('help') + tr('settings.m166') + '</h3>' +
      '<div class="ref-list">' + refs.map(function (r) {
        return '<a class="ref-link" href="' + r[1] + '" target="_blank" rel="noopener"><span class="grow"><b>' + esc(r[0]) + '</b><span>' + esc(r[2]) + '</span></span>' + icon('external') + '</a>';
      }).join('') + '</div>' +
      '<p class="hint">' + tr('settings.m167') + REPO_URL + '</p>' +
      '</div></div>';
  }

  function renderSettings() {
    var content = '<div class="page-head"><div><h1>' + tr('settings.m168') + '</h1><div class="sub">' + tr('settings.m169') + '</div></div></div>' +
      settingsTabBar();
    var section = '';
    if (ui.settingsTab === 'transcode') section = transcodeSection();
    else if (ui.settingsTab === 'lowMemory') section = lowMemorySection();
    else if (ui.settingsTab === 'account') section = accountSection();
    else if (ui.settingsTab === 'about') section = aboutSection();
    else section = appearanceSection();
    content += '<div class="tab-panel' + (ui.settingsTabAnim ? ' tab-enter' : '') + '">' + section + '</div>';
    adminShell('settings', content);
    ui.settingsTabAnim = false;
    updateFontStatus();
  }

  /* ---------- 背景弹层 ---------- */

  function openBgModal(scheme, slot) {
    ui.bgTarget = { scheme: scheme, slot: slot };
    ui.bgDraft = state.settings.appearance[scheme][slot] || '';
    ui.bgMode = 'local';
    ui.bgDelivery = 'direct';
    renderBgModal();
  }

  function renderBgModal() {
    var label = ui.bgTarget.slot === 'playBg' ? tr('bg.m001') : tr('bg.m002');
    var current = state.settings.appearance[ui.bgTarget.scheme][ui.bgTarget.slot] || '';
    var body = '<div class="modal-body">' +
      '<div class="seg"><button class="seg-btn' + (ui.bgMode === 'local' ? ' active' : '') + '" data-action="bg-mode" data-mode="local">' + tr('bg.m003') + '</button><button class="seg-btn' + (ui.bgMode === 'url' ? ' active' : '') + '" data-action="bg-mode" data-mode="url">URL</button></div>';
    if (ui.bgMode === 'local') {
      body += '<div class="field"><label for="bg-file">' + tr('bg.m004') + '</label><input class="input" id="bg-file" type="file" accept="image/*"><span class="hint">' + tr('bg.m005') + ' 2MB ' + tr('bg.m006') + '</span></div>';
    } else {
      body += '<div class="field"><label for="bg-url">' + tr('bg.m007') + ' URL</label><input class="input" id="bg-url" value="' + (current.indexOf('data:') === 0 ? '' : esc(current)) + '"></div>' +
        '<p class="hint">' + tr('bg.m010') + '</p>';
    }
    body += '<div class="bg-row"><div class="bg-thumb" style="background-image:' + (ui.bgDraft ? cssUrlAttr(ui.bgDraft) : 'none') + '"></div><div class="info"><b>' + tr('bg.m011') + '</b><span>' + (ui.bgDraft ? tr('bg.m012') : tr('bg.m013')) + '</span></div></div>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn btn-danger" data-action="bg-remove">' + tr('bg.m014') + '</button><span class="grow"></span><button class="btn" data-action="modal-close">' + tr('bg.m015') + '</button><button class="btn btn-primary" data-action="bg-apply">' + tr('bg.m016') + '</button></div>';
    openModal(modalHead(tr('bg.m017') + label, tr('bg.m018')) + body, true, { editKey: 'bg', editKind: 'bg', draft: true });
  }

  /* ---------- 时钟 ---------- */

  function updateCacheIndicators() {
    var queueText = queueCacheText();
    $$('[data-cache-live]').forEach(function (el) { el.textContent = queueText; });
    var status = $('#cache-status');
    if (status) status.textContent = cacheHint();
    var btn = $('#cache-mode-btn');
    if (btn) btn.disabled = !cacheIsReady();
  }


  /* ---------- 事件 ---------- */

  document.addEventListener('click', function (e) {
    var veil = e.target.closest('[data-veil]');
    if (veil && !e.target.closest('.modal')) {
      var lockedModal = veil.querySelector('.modal[data-locked]');
      if (lockedModal) return;
      requestCloseModal();
      return;
    }
    var el = e.target.closest('[data-action]');
    if (ui.volumeOpen && !e.target.closest('[data-volume-pop]') && !(el && el.getAttribute('data-action') === 'toggle-volume')) {
      ui.volumeOpen = false;
      updateVolumeUI();
    }
    if (!el) return;
    var a = el.getAttribute('data-action');
    var id = el.getAttribute('data-id');

    if (a === 'modal-close') { requestCloseModal(); return; }
    if (a === 'discard-confirm') {
      var discLayers = activeModalLayers();
      var discTop = discLayers.length ? discLayers[discLayers.length - 1] : null;
      if (discTop) {
        discTop.remove();
        restoreModalStack();
      }
      var underLayers = activeModalLayers();
      var underModal = underLayers.length ? underLayers[underLayers.length - 1].querySelector('.modal') : null;
      ui.modalReturnFocus = null;
      if (underModal && underModal._tmrOnDiscard) underModal._tmrOnDiscard();
      closeModal();
      return;
    }
    if (a === 'confirm-cancel') {
      closeModal();
      return;
    }
    if (a === 'confirm-ok') {
      var layers = activeModalLayers();
      var top = layers.length ? layers[layers.length - 1] : null;
      var modal = top ? top.querySelector('.modal') : null;
      var cb = modal && modal._tmrConfirmCb;
      if (modal) modal._tmrConfirmCb = null;
      if (top) {
        top.remove();
        restoreModalStack();
      }
      if (cb) cb(true);
      return;
    }
    if (a === 'upload-toggle-pause') {
      if (ui.upload) {
        ui.upload.paused = !ui.upload.paused;
        var pauseBtn = el;
        if (pauseBtn) pauseBtn.textContent = ui.upload.paused ? tr('import.m106') : tr('import.m105');
        setUploadSummary(ui.upload.paused ? tr('import.m107') : tr('import.m108'));
      }
      return;
    }
    if (a === 'close-drawer') { toggleDrawer(false); return; }

    switch (a) {
      case 'toggle-play': togglePlay(); break;
      case 'play-unlock': unlockPlay(); break;
      case 'open-history': openHistory(); break;
      case 'toggle-volume': toggleVolumePop(); break;
      case 'volume-reset': resetVolume(); break;
      case 'open-listen-settings': openListenSettings(); break;
      case 'listen-mode': setListenMode(el.getAttribute('data-mode')); break;
      case 'local-cache-clear':
        confirmBox(tr('play.m073'), tr('play.m074'), tr('play.m075'), true, function (ok) {
          if (!ok) return;
          clearLocalCache('manual');
          toast(tr('play.m076'));
          updateLocalCacheUI();
        });
        break;
      case 'open-about': openAbout(); break;
      case 'globe-info': globeInfo(); break;
      case 'logout':
        api('/api/admin/logout', { method: 'POST', body: {} }).catch(function () {}).then(function () {
          state.loggedIn = false;
          navigate('/admin/login');
        });
        break;
      case 'setup-submit': setupSubmit(); break;
      case 'setup-lang':
        state.settings.language = el.getAttribute('data-lang') === 'en' ? 'en' : 'zh-CN';
        ui.setupLang = state.settings.language;
        applyAppearance();
        if (!ui.setupAccount) state.settings.aboutMarkdown = defaultAboutMarkdown();
        state.onboarding.step = 1;
        renderSetup();
        startSetupEnvCheck();
        break;
      case 'setup-next':
        state.onboarding.step = Math.min(4, (Number(state.onboarding.step) || 0) + 1);
        save();
        renderSetup();
        break;
      case 'setup-account-next': setupAccountNext(); break;
      case 'setup-back':
        state.onboarding.step = Math.max(0, (Number(state.onboarding.step) || 0) - 1);
        save();
        renderSetup();
        break;
      case 'setup-storage-add': openSetupStorageModal(null); break;
      case 'setup-storage-edit': openSetupStorageModal(Number(el.getAttribute('data-idx'))); break;
      case 'setup-storage-remove': removeSetupStorage(Number(el.getAttribute('data-idx'))); break;
      case 'setup-storage-test': testSetupStorage(Number(el.getAttribute('data-idx'))); break;
      case 'setup-storage-test-draft': testSetupStorageDraft(); break;
      case 'setup-env-check':
        startSetupEnvCheck();
        break;
      case 'login-submit': loginSubmit(); break;
      case 'queue-start': queueStart(); break;
      case 'cache-mode-setting':
        state.settings.cacheMode = el.getAttribute('data-mode') === 'immediate' ? 'immediate' : 'deferred';
        if ($('#veil-root .modal')) {
          if (routeName() === 'admin/queue') openQueueSettings(true);
          else if (routeName() === 'admin/import') openImportSettings();
          break;
        }
        persistSettingsNow();
        render();
        toast(state.settings.cacheMode === 'immediate' ? tr('events.m001') : tr('events.m002'));
        break;
      case 'copy-repo':
        try {
          navigator.clipboard.writeText(REPO_URL).then(function () { toast(tr('events.m003')); });
        } catch (e) { toast(REPO_URL); }
        break;
      case 'storage-add': openStorageModal(null); break;
      case 'storage-edit': openStorageModal(el.getAttribute('data-id')); break;
      case 'storage-save': saveStorage(); break;
      case 'storage-delete': deleteStorage(el.getAttribute('data-id')); break;
      case 'storage-delete-migrate': migrateStorageThenDelete(el.getAttribute('data-id')); break;
      case 'storage-delete-purge': purgeStorageThenDelete(el.getAttribute('data-id')); break;
      case 'storage-test': testStorage(id); break;
      case 'storage-test-draft': testStorageDraft(); break;
      case 'set-storage-tab': goStorageTab(el.getAttribute('data-tab')); break;
      case 'orig-sort-col': toggleOrigSort(el.getAttribute('data-key')); break;
      case 'orig-move': openOriginalsMove([el.getAttribute('data-id')]); break;
      case 'orig-remove': removeOriginals([el.getAttribute('data-id')]); break;
      case 'orig-batch-move': openOriginalsMove(); break;
      case 'orig-batch-remove': removeOriginals(); break;
      case 'orig-move-confirm': confirmOriginalsMove(); break;
      case 'cleanup-retry': retryRemoteCleanup(Number(id), el); break;
      case 'cleanup-force': forceRemoteCleanup(Number(id)); break;
      case 'cleanup-retry-selected': retryCleanupBulk(cleanupSelectedIds()); break;
      case 'cleanup-retry-all': retryCleanupBulk([]); break;
      case 'cleanup-remove-selected': removeCleanupBulk(cleanupSelectedIds()); break;
      case 'transfer-pause-toggle': toggleTransferPause(); break;
      case 'transfer-remove-selected': openRemoveTransfers(); break;
      case 'transfer-remove-confirm': removeSelectedTransfers(); break;
      case 'transfer-retry-all': retryAllTransfers(); break;
      case 'transfer-clear-all': openClearTransfers(); break;
      case 'transfer-clear-confirm': clearAllTransfers(); break;
      case 'transfer-clear-done': openClearDoneTransfers(); break;
      case 'transfer-clear-done-confirm': clearDoneTransfers(); break;
      case 'toggle-drawer': toggleDrawer(); break;

      case 'set-settings-tab':
        ui.settingsTab = el.getAttribute('data-tab');
        ui.settingsTabAnim = true;
        render();
        break;
      case 'dock-state-edit':
        ui.dockEditState = el.getAttribute('data-mode') === 'hidden' ? 'hidden' : 'active';
        $$('[data-action="dock-state-edit"]').forEach(function (btn) {
          btn.classList.toggle('active', btn.getAttribute('data-mode') === ui.dockEditState);
        });
        $$('[data-dp-scene]').forEach(function (scene) {
          scene.classList.toggle('selected', scene.getAttribute('data-dp-scene') === ui.dockEditState);
        });
        var dockFields = $('#dock-state-fields');
        if (dockFields) dockFields.innerHTML = dockStateFieldsInner(ui.dockEditState);
        break;
      case 'appearance-mode':
        state.settings.appearance.mode = el.getAttribute('data-mode');
        persistSettingsNow(); applyAppearance(); render();
        toast(state.settings.appearance.mode === 'system' ? tr('events.m007') : tr('events.m008') + (state.settings.appearance.mode === 'light' ? tr('events.m009') : tr('events.m010')));
        break;
      case 'font-source':
        var fsrc = el.getAttribute('data-source');
        state.settings.appearance.font.source = fsrc === 'local' ? 'local' : (fsrc === 'system' ? 'system' : 'url');
        persistSettingsNow(); applyAppearance(); render();
        break;
      case 'font-delivery':
        state.settings.appearance.font.source = el.getAttribute('data-mode') === 'mirror' ? 'mirror' : 'url';
        persistSettingsNow(); render();
        break;
      case 'apply-font':
        applyFontSettings();
        break;
      case 'reset-font':
        confirmBox(tr('events.m013'), tr('events.m014') + ' MiSans VF ' + tr('events.m015'), tr('events.m016'), false, function (ok) {
          if (!ok) return;
          state.settings.appearance.font = { source: 'url', url: DEFAULT_FONT_URL, family: DEFAULT_FONT_FAMILY, dataUrl: '', fileName: '' };
          persistSettingsNow(); applyAppearance(); render();
          toast(tr('events.m017'));
        });
        break;
      case 'artwork-save':
        saveArtworkSettings();
        break;
      case 'artwork-clear':
        clearArtwork();
        break;
      case 'favicon-save':
        saveFaviconSettings();
        break;
      case 'favicon-clear':
        clearFaviconSlot(el.getAttribute('data-slot'));
        break;
      case 'favicon-reset':
        resetFavicon();
        break;
      case 'bg-open': openBgModal(el.getAttribute('data-scheme'), el.getAttribute('data-slot')); break;
      case 'bg-reset':
        state.settings.appearance[el.getAttribute('data-scheme')][el.getAttribute('data-slot')] = '';
        persistSettingsNow(); applyAppearance(); render();
        toast(tr('events.m018'));
        break;
      case 'bg-mode': ui.bgMode = el.getAttribute('data-mode'); renderBgModal(); break;
      case 'bg-delivery': ui.bgDelivery = el.getAttribute('data-mode'); renderBgModal(); break;
      case 'bg-remove': ui.bgDraft = ''; renderBgModal(); break;
      case 'bg-apply':
        applyBg();
        break;

      case 'page-prev':
        changePage(el.getAttribute('data-page-key'), (Number(ui.pages[el.getAttribute('data-page-key')]) || 1) - 1);
        break;
      case 'page-next':
        changePage(el.getAttribute('data-page-key'), (Number(ui.pages[el.getAttribute('data-page-key')]) || 1) + 1);
        break;

      case 'queue-stop': queueStop(); break;
      case 'queue-settings': openQueueSettings(); break;
      case 'queue-settings-save': saveQueueSettings(); break;
      case 'queue-reset-shuffle': resetQueueShuffle(); break;
      case 'queue-add': openQueueAdd(); break;
      case 'queue-add-pl': queueAddPlaylist(id); break;
      case 'queue-shuffle': queueShuffle(); break;
      case 'queue-clear': queueClear(); break;
      case 'queue-up': queueMove(Number(el.getAttribute('data-idx')), -1); break;
      case 'queue-down': queueMove(Number(el.getAttribute('data-idx')), 1); break;
      case 'queue-remove': queueRemoveAt(Number(el.getAttribute('data-idx'))); break;

      case 'lib-select-dir':
        ui.libraryDir = el.getAttribute('data-dir');
        ui.search = '';
        ui.searchResults = null;
        ui.selected = {};
        ui.batchMode.lib = false;
        ui.selAnchor.lib = null;
        resetPage('library');
        render();
        break;
      case 'toggle-side-panel':
        var panelKey = el.getAttribute('data-key');
        ui.sidePanels[panelKey] = !ui.sidePanels[panelKey];
        try { localStorage.setItem('tmr.sidePanels', JSON.stringify(ui.sidePanels)); } catch (e) {}
        render();
        break;
      case 'batch-mode': toggleBatch(el.getAttribute('data-key')); break;
      case 'sel-all': selectAllBatch(el.getAttribute('data-key')); break;
      case 'sel-invert': invertBatch(el.getAttribute('data-key')); break;
      case 'sel-clear': clearBatch(el.getAttribute('data-key')); break;
      case 'batch-exit': setBatchMode(el.getAttribute('data-key'), false); break;
      case 'incoming-delete': openIncomingDelete(); break;
      case 'batch-queue':
        queueAdd(Object.keys(ui.selected).map(function (tid) { return { trackId: tid }; }));
        ui.selected = {};
        ui.batchMode.lib = false;
        ui.selAnchor.lib = null;
        toast(tr('events.m019'));
        render();
        break;
      case 'batch-playlist':
        openPlaylistPicker(Object.keys(ui.selected));
        break;
      case 'batch-delete': openBatchDelete(); break;
      case 'batch-delete-ok': doBatchDelete(); break;
      case 'batch-clear': clearBatch('lib'); break;
      case 'batch-move': openLibTarget(true); break;
      case 'batch-copy': openLibTarget(false); break;
      case 'batch-retranscode': openLibRetranscode(); break;
      case 'lib-target-ok': doLibTarget(); break;
      case 'lib-retrans-ok': doLibRetranscode(); break;
      case 'retrans-queue-remove': retransQueueRemove(); break;
      case 'track-retry-upload': retryTrackUpload(id); break;
      case 'track-queue':
        queueAdd([{ trackId: id }]);
        toast(tr('events.m020'));
        break;
      case 'lib-more': openLibMore(id); break;
      case 'lib-original-open': openOriginalSourceModal(id); break;
      case 'lib-save-meta': saveLibMeta(id); break;
      case 'lib-more-playlist':
        closeModal(); openPlaylistPicker([id]);
        break;
      case 'lib-more-retrans':
        retranscodeTrack(id);
        break;
      case 'lib-original-upload':
        chooseOriginalUpload(id);
        break;
      case 'lib-original-remove':
        removeOriginalAudio(id);
        break;
      case 'orig-replace-confirm':
        commitPreparedOriginal();
        break;
      case 'lib-retrans-use-current':
        fillRetransMeta('current');
        break;
      case 'lib-retrans-use-original':
        fillRetransMeta('original');
        break;
      case 'lib-retrans-start':
        startRetranscodeWithMeta();
        break;
      case 'lib-more-delete':
        closeModal(); ui.refsTrack = id; renderRefsModal();
        break;
      case 'ref-remove': removeRef(el.getAttribute('data-kind'), el.getAttribute('data-pid')); break;
      case 'delete-confirm': deleteTrack(); break;
      case 'new-dir': openNewDir(); break;
      case 'new-dir-ok': createDir(); break;
      case 'dir-more': openDirMore(el.getAttribute('data-dir')); break;
      case 'dir-move-save': saveDirMove(); break;
      case 'dir-new-child': openNewDir(ui.dirModalId); break;
      case 'dir-delete-open': openDirDelete(ui.dirModalId); break;
      case 'dir-del-create': createDirDeleteTarget(); break;
      case 'dir-delete-all': doDirDelete('delete'); break;
      case 'dir-delete-merge': doDirDelete('merge'); break;
      case 'lib-settings': openLibrarySettings(); break;
      case 'lib-settings-save': saveLibrarySettings(); break;
      case 'lib-sort-col': toggleLibrarySort(el.getAttribute('data-key')); break;
      case 'lib-col-grip': break;
      case 'lib-refresh':
        Promise.all([refreshDirs(), refreshTracks()]).then(function () {
          if (ui.search.trim()) runLibrarySearch();
          else render();
          toast(tr('library.m084'));
        }).catch(function (e) { notifyError(e); });
        break;
      case 'lib-breadcrumb':
        ui.libraryDir = el.getAttribute('data-dir') || '';
        ui.search = '';
        ui.searchResults = null;
        resetPage('library');
        renderLibrary();
        break;
      case 'lib-upload': libraryUpload(); break;

      case 'pl-select': plSelect(id); break;
      case 'pl-item-more': openPlItemMore(Number(id)); break;
      case 'pl-item-save': savePlItemMore(Number(id)); break;
      case 'pl-item-delete': deletePlItem(Number(id)); break;
      case 'pl-settings': openPlSettings(); break;
      case 'pl-settings-save': savePlSettings(); break;
      case 'pl-refresh':
        Promise.all([refreshPlaylists(), refreshTracks()]).then(function () {
          render();
          toast(tr('playlists.m061'));
        }).catch(function (e) { notifyError(e); });
        break;
      case 'pl-new': openNewPlaylist(); break;
      case 'pl-new-ok': createPlaylist(); break;
      case 'pl-add-items': openPlAddItems(); break;
      case 'pl-add-ok': plAddOk(); break;
      case 'pl-to-queue': plToQueue(); break;
      case 'pl-up':
      case 'pl-down':
        plMove(Number(el.getAttribute('data-idx')), a === 'pl-up' ? -1 : 1);
        break;
      case 'pl-more': openPlMore(Number(el.getAttribute('data-idx'))); break;
      case 'pl-more-save': savePlMore(Number(el.getAttribute('data-idx'))); break;
      case 'pl-more-remove': removePlItem(Number(el.getAttribute('data-idx'))); break;
      case 'pl-batch-remove': removePlSelection(); break;
      case 'pl-batch-copy': openPlTarget(false); break;
      case 'pl-batch-move': openPlTarget(true); break;
      case 'pl-target-ok': doPlTransfer(); break;
      case 'pl-batch-clear': setBatchMode('pl', false); break;

      case 'import-start': importStart(); break;
      case 'import-refresh': refreshImportLists(); break;
      case 'import-retry': importRetry(Number(el.getAttribute('data-idx'))); break;
      case 'import-upload': importUpload(); break;
      case 'import-settings': openImportSettings(); break;
      case 'import-settings-save': saveImportSettings(); break;
      case 'import-pause-all': pauseAllImports(); break;
      case 'import-resume-all': resumeAllImports(); break;
      case 'import-dir-ok': importDirOk(); break;
      case 'import-dir-create': importCreateDir(); break;
      case 'import-pause': openImportPause(); break;
      case 'import-pause-wait': doImportPause(false); break;
      case 'import-pause-now': doImportPause(true); break;
      case 'import-resume': importResume(); break;
      case 'import-delete': openImportDelete(); break;
      case 'import-delete-recycle': doImportDelete('recycle'); break;
      case 'import-delete-discard': doImportDelete('discard'); break;
      case 'import-clear-finished': clearFinishedJobs(); break;
      case 'import-batch-clear': setBatchMode('jobs', false); break;
      case 'set-import-tab':
        ui.importTab = el.getAttribute('data-tab');
        resetBatchState();
        ui.importTabAnim = true;
        render();
        if (ui.importTab === 'incoming') refreshIncomingFiles().then(render).catch(function (err) { toast(err.message); });
        break;

      case 'listener-kick': kickListener(id); break;
      case 'listeners-more': openListenersModal(); break;
      case 'admin-save': saveAdminAccount(); break;
      case 'reset-demo': resetDemo(); break;
      case 'factory-reset-open': openFactoryReset(); break;
      case 'factory-reset-submit': submitFactoryReset(); break;
      case 'pick-pl-ok': pickPlaylistOk(); break;
      case 'picker-ok': submitPlaylistPicker(); break;
      case 'picker-create': createPickerPlaylist(); break;
    }
  });

  document.addEventListener('pointerdown', function (e) {
    var grip = e.target.closest('.col-grip');
    if (!grip) return;
    var table = grip.closest('.lib-table');
    var col = grip.getAttribute('data-col');
    if (!table || !col) return;
    e.preventDefault();
    e.stopPropagation();
    var varName = '--lib-' + col + '-w';
    var startX = e.clientX;
    var startWidth = libColWidths[col] || 96;
    document.body.classList.add('col-resizing');
    function onColumnMove(ev) {
      var width = Math.max(60, Math.min(320, startWidth + ev.clientX - startX));
      libColWidths[col] = width;
      table.style.setProperty(varName, width + 'px');
    }
    function onColumnUp() {
      document.removeEventListener('pointermove', onColumnMove);
      document.body.classList.remove('col-resizing');
      try { localStorage.setItem(LIB_WIDTH_KEY, JSON.stringify(libColWidths)); } catch (err) { /* 忽略 */ }
    }
    document.addEventListener('pointermove', onColumnMove);
    document.addEventListener('pointerup', onColumnUp, { once: true });
  });

  document.addEventListener('change', function (e) {
    var t = e.target;

    if (t.hasAttribute && t.hasAttribute('data-page-size')) {
      var pageKey = t.getAttribute('data-page-size');
      setPageSize(pageKey, Number(t.value));
      resetPage(pageKey);
      refreshPaged(pageKey);
      return;
    }
    if (t.hasAttribute && t.hasAttribute('data-pick-track')) {
      var pickID = t.getAttribute('data-pick-track');
      if (t.checked) ui.plAddPicks[pickID] = true;
      else delete ui.plAddPicks[pickID];
      return;
    }
    if (t.id === 'lib-sort') {
      ui.librarySort = t.value || 'added-desc';
      resetPage('library');
      refreshLibraryRows();
      return;
    }
    if (t.id === 'orig-storage') {
      ui.origStorage = t.value || '';
      ui.origSelected = {};
      resetPage('originals');
      refreshOriginalsRows();
      return;
    }
    if (t.id === 'orig-sort') {
      ui.origSort = t.value || 'added-desc';
      resetPage('originals');
      refreshOriginalsRows();
      return;
    }
    if (t.hasAttribute && t.hasAttribute('data-sel-all')) {
      var allKey = t.getAttribute('data-sel-all');
      if (allKey) {
        if (t.checked) selectAllBatch(allKey);
        else clearBatch(allKey);
      }
      return;
    }
    if (t.hasAttribute && t.hasAttribute('data-sel-check')) {
      var selKey = t.getAttribute('data-sel-check');
      selToggle(selKey, t.getAttribute('data-sel-id'), false);
      return;
    }
    if (t.id === 'bg-file' && t.files && t.files[0]) {
      var file = t.files[0];
      if (file.size > 16 * 1048576) { toast(tr('events.m024') + ' 16MB' + commaSep() + tr('events.m025')); return; }
      ui.bgFile = file;
      revokeBlobUrl(ui.bgDraft);
      ui.bgDraft = URL.createObjectURL(file);
      renderBgModal();
      return;
    }
    if (t.id === 'font-file' && t.files && t.files[0]) {
      var ff = t.files[0];
      if (ff.size > 32 * 1048576) { toast(tr('events.m026') + ' 32MB' + commaSep() + tr('events.m027')); return; }
      ui.fontFile = ff;
      ui.fontDraft = ff.name;
      return;
    }
    if (t.id === 'artwork-file' && t.files && t.files[0]) {
      var artFile = t.files[0];
      if (artFile.size > 8 * 1048576) { toast(tr('settings.m258')); return; }
      ui.artworkFile = artFile;
      var artPreview = $('#artwork-preview');
      if (artPreview) {
        var artImg = artPreview.querySelector('img');
        revokeBlobUrl(artImg && artImg.src);
        artPreview.classList.remove('favicon-empty');
        artPreview.innerHTML = '<img alt="">';
        artPreview.querySelector('img').src = URL.createObjectURL(artFile);
      }
      return;
    }
    if (t.id.indexOf('favicon-') === 0 && t.files && t.files[0]) {
      var favFile = t.files[0];
      if (favFile.size > 2 * 1048576) {
        t.value = '';
        toast(tr('events.m024') + ' 2MB' + commaSep() + tr('events.m025'));
        return;
      }
      var size = t.id.split('-')[1];
      var preview = $('#favicon-preview-' + size);
      if (preview) {
        revokeBlobUrl(preview.querySelector('img') && preview.querySelector('img').src);
        preview.classList.remove('favicon-empty');
        preview.innerHTML = '<img alt="">';
        preview.querySelector('img').src = URL.createObjectURL(favFile);
      }
      return;
    }
    if (t.id === 'setup-keep-original') {
      ui.setupKeepOriginal = t.checked;
      renderSetup();
      return;
    }
    if (t.id === 'setup-keep-storage') {
      ui.setupKeepStorage = t.value || 'local';
      return;
    }
    if (t.hasAttribute('data-brand')) {
      var brand = t.value.trim() || DEFAULT_BRAND;
      state.brand = brand;
      save();
      applyAppearance();
      render();
      return;
    }
    if (t.id === 'st-type') {
      var isDav = t.value === 'webdav';
      $$('.storage-fields-s3').forEach(function (el) { el.style.display = isDav ? 'none' : ''; });
      $$('.storage-fields-webdav').forEach(function (el) { el.style.display = isDav ? '' : 'none'; });
      return;
    }
    if (t.id === 'local-cache-off') {
      localCache.enabled = !t.checked;
      writeLocalCacheSettings();
      if (localCache.enabled) {
        if (navigator.storage && navigator.storage.persist) navigator.storage.persist().catch(function () {});
      } else {
        clearLocalCache('disabled');
      }
      if (player.mode === 'cache' && player.wantPlay) startAudio();
      refreshListenSettings();
      return;
    }
    if (t.id === 'local-cache-memory') {
      localCache.memorySeconds = Math.max(30, Math.min(60, Number(t.value) || 60));
      writeLocalCacheSettings();
      if (player.hls && player.mode === 'cache') {
        player.hls.config.maxBufferLength = cacheBufferSeconds() + 15;
        player.hls.config.maxMaxBufferLength = cacheBufferSeconds() + 60;
      }
      updateLocalCacheUI();
      return;
    }
    if (t.hasAttribute('data-setting')) {
      var key = t.getAttribute('data-setting');
      if (key === 'playPassword') return;
      var numeric = key === 'bitrate' || key === 'cacheSeconds' || key === 'sidebarWidth' || key === 'idleWakePx' || key === 'shuffleAfter';
      var val;
      if (t.type === 'checkbox') val = t.checked;
      else if (t.type === 'range' || t.type === 'number' || numeric) val = Number(t.value);
      else val = t.value;
      if (key === 'shuffleAfter') {
        val = Math.round(Math.max(0, Math.min(9999, Number(val) || 0)));
        if (String(t.value) !== String(val)) t.value = String(val);
      }
      settingsPathSet(key, val);
      save();
      if (key === 'cacheExtended') {
        if (!val && Number(state.settings.cacheSeconds) > 600) state.settings.cacheSeconds = 600;
        var fields = $('#s-cache-fields');
        if (fields) fields.innerHTML = cacheSliderInner(state.settings);
      }
      if (key === 'language') {
        applyAppearance();
        render();
        return;
      }
      if (key === 'motion' || key === 'aboutMarkdown' || key === 'displayOrder' || key === 'keepOriginalStorage') {
        applyAppearance();
        return;
      }
      if (key === 'showAdmin') { render(); return; }
      if (key === 'idleWakePx') return;
      if (key.indexOf('appearance.') === 0) {
        applyAppearance();
        if (key.indexOf('.accent') > 0) render();
      }
      else if (key.indexOf('dock.') === 0) {
        applyDockVars();
        syncDockPreview();
      }
      if (key === 'appearance.mode') { applyAppearance(); render(); }
      return;
    }
  });

  document.addEventListener('input', function (e) {
    var t = e.target;
    if (t.hasAttribute && t.hasAttribute('data-volume-range')) {
      setVolumePercent(Number(t.value));
      return;
    }
    if (t.id === 'lib-search') {
      ui.search = t.value;
      clearTimeout(ui.searchTimer);
      if (!ui.search.trim()) runLibrarySearch();
      else ui.searchTimer = setTimeout(runLibrarySearch, 250);
      return;
    }
    if (t.id === 'orig-search') {
      ui.origSearch = t.value;
      resetPage('originals');
      refreshOriginalsRows();
      return;
    }
    if (t.id === 'local-cache-memory') {
      var lv = $('#local-cache-memory-val');
      if (lv) lv.textContent = t.value + ' ' + tr('play.m066');
      return;
    }
    if (t.id === 's-cache') { var v1 = $('#s-cache-val'); if (v1) v1.textContent = t.value + ' ' + tr('events.m029'); }
    if (t.id && t.id.indexOf('s-dock-') === 0) {
      settingsPathSet(t.getAttribute('data-setting'), Number(t.value));
      var v2 = $('#' + t.id + '-val');
      if (v2) v2.textContent = Math.round(Number(t.value) * 100) + '%';
      syncDockPreview();
    }
    if (t.id === 's-idle-wake') {
      settingsPathSet('idleWakePx', Number(t.value));
      var v3 = $('#s-idle-wake-val');
      if (v3) v3.textContent = t.value + ' px';
    }
  });

  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Escape') return;
    if (ui.idleHidden) { wakePlay(); return; }
    requestCloseModal();
  });

  function onRouteHistory() {
    closeModal();
    wakePlay();
    renderNav();
  }
  window.addEventListener('popstate', onRouteHistory);
  window.addEventListener('hashchange', function () {
    if (location.hash.indexOf('#/') === 0) migrateLegacyRoute();
    onRouteHistory();
  });
  document.addEventListener('click', function (e) {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    var link = e.target && e.target.closest ? e.target.closest('a[href]') : null;
    if (!link || (link.target && link.target !== '_self') || link.hasAttribute('download')) return;
    var url;
    try { url = new URL(link.getAttribute('href'), location.href); } catch (err) { return; }
    if (url.origin !== location.origin) return;
    if (url.pathname === '/' || url.pathname === '/play' || url.pathname === '/admin' ||
        url.pathname.indexOf('/admin/') === 0) {
      e.preventDefault();
      navigate(url.pathname);
    }
  });
  try {
    var mq = window.matchMedia('(prefers-color-scheme: light)');
    mq.addEventListener('change', function () {
      if (state.settings.appearance.mode === 'system') { applyAppearance(); render(); }
    });
  } catch (e) { /* 旧浏览器忽略 */ }


  function openFactoryReset() {
    openModal(
      modalHead(tr('settings.m188'), tr('settings.m191')) +
      '<div class="modal-body">' +
      '<p class="hint">' + tr('factory.m001') + '</p>' +
      '<div class="field"><label for="fr-pass">' + tr('factory.m002') + '</label><input class="input" id="fr-pass" type="password"></div>' +
      '<div class="field"><label for="fr-confirm">' + tr('factory.m003') + '</label><input class="input" id="fr-confirm" placeholder="RESET"></div>' +
      '<div class="set-field"><div class="info"><b>' + tr('factory.m004') + '</b><span>' + tr('factory.m005') + '</span></div><label class="switch"><input type="checkbox" id="fr-local" checked><span class="track"></span></label></div>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m197') + '</b><span>' + tr('settings.m198') + '</span></div><label class="switch"><input type="checkbox" id="fr-remote" checked><span class="track"></span></label></div>' +
      '<p class="hint">' + tr('settings.m199') + '</p>' +
      '<p class="hint" id="fr-error" style="color:var(--danger);min-height:16px"></p>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('modal.m002') + '</button><button class="btn btn-danger" data-action="factory-reset-submit">' + tr('settings.m200') + '</button></div>',
      false,
      { draft: true }
    );
  }

  async function submitFactoryReset() {
    var password = (($('#fr-pass') || {}).value || '');
    var confirm = (($('#fr-confirm') || {}).value || '').trim();
    var err = $('#fr-error');
    if (!password) { if (err) err.textContent = tr('factory.m006'); return; }
    if (confirm !== 'RESET') { if (err) err.textContent = tr('settings.m201'); return; }
    try {
      var res = await api('/api/admin/factory-reset', {
        method: 'POST',
        body: {
          password: password, confirm: confirm,
          purgeLocalOriginals: !!(($('#fr-local') || {}).checked),
          purgeRemoteOriginals: !!(($('#fr-remote') || {}).checked)
        }
      });
      try { localStorage.removeItem(STORE_KEY); } catch (e) {}
      toast(res.warning || tr('settings.m202'));
      try { history.replaceState(null, '', '/admin/setup'); } catch (e) { /* 忽略 */ }
      setTimeout(function () { location.reload(); }, 500);
    } catch (e) {
      if (err) err.textContent = errorText(e);
    }
  }

  function resetDemo() {
    confirmBox(tr('events.m033'), tr('events.m034'), tr('events.m035'), true, function (ok) {
      if (!ok) return;
      try { localStorage.removeItem(STORE_KEY); } catch (e) {}
      state = seed();
      ui.selected = {};
      ui.libraryDir = 'default';
      ui.search = '';
      ui.playlistId = state.playlists[0].id;
      ui.settingsTab = 'appearance';
      ui.dockEditState = 'active';
      clearTimeout(ui.idleTimer);
      clearTimeout(ui.suppressTimer);
      ui.idleHidden = false;
      ui.suppressClick = false;
      resetWakeTravel();
      applyAppearance();
      toast(tr('events.m036'));
      navigate('/');
    });
  }

  /* ---------- 字体与背景应用 ---------- */



  /* ---------- 服务端数据层 ---------- */

  var adminState = { prefetch: null, dirPaths: {}, lastQueue: 0, lastImport: 0, lastListeners: 0, lastTransfers: 0, transferActive: false, importSig: '', queueSig: '', settingsTimer: null, settingsSaving: false, settingsPending: false, settingsVersion: 0, settingsBaseline: null, cleanup: [] };

  function adaptDirs(list) {
    var byID = {};
    list.forEach(function (d) { byID[d.id] = d; });
    adminState.dirPaths = {};
    list.forEach(function (d) { adminState.dirPaths[d.id] = d.path; });
    return list.map(function (d) {
      var parent = d.parentId && byID[d.parentId] ? byID[d.parentId].path : null;
      return { id: d.path, dirId: d.id, name: d.name, parent: parent, system: !!d.system };
    });
  }

  function adaptTrack(t) {
    return {
      id: t.id, dirId: t.dirId, dir: adminState.dirPaths[t.dirId] || 'default',
      title: t.title, artist: t.artist, album: t.album,
      duration: (Number(t.durationMs) || 0) / 1000, durationMs: t.durationMs,
      bitrate: t.bitrate, sampleRate: t.sampleRate, channels: t.channels,
      size: (Number(t.sizeBytes) || 0) / 1048576, addedAt: t.createdAt,
      originalKept: !!t.originalKept, remoteSynced: !!t.remoteSynced,
      originalStorage: t.originalStorage || 'local',
      originalName: t.originalName || '', originalKey: t.originalKey || '', originalPath: t.originalPath || '',
      originalSizeBytes: Number(t.originalSizeBytes) || 0, sourceSha256: t.sourceSha256 || '',
      remoteState: t.remoteState || '', remoteError: t.remoteError || '', segmentCount: t.segmentCount
    };
  }

  function adaptPlaylistList(list, itemsByID) {
    return list.map(function (p) {
      var items = itemsByID[p.id] || [];
      return { id: p.id, name: p.name, itemCount: p.itemCount, items: items, showArtist: p.showArtist !== false, showAlbum: !!p.showAlbum };
    });
  }

  function adaptJob(j) {
    return {
      jobId: j.id, name: j.originalName, size: (Number(j.sizeBytes) || 0) / 1048576,
      status: j.status === 'ready' ? 'done' : j.status, rawStatus: j.status, dirId: j.dirId || null,
      progress: Number(j.progress) || 0, error: j.error || '', trackId: j.trackId || '',
      bitrate: Number(j.bitrate) || 0, remoteState: j.remoteState || '', remoteError: j.remoteError || '',
      queueNo: Number(j.queueNo) || 0
    };
  }

  function adaptIncomingFile(f) {
    return {
      name: f.name, path: f.path || f.name,
      size: (Number(f.sizeBytes) || 0) / 1048576,
      modTime: Number(f.modTime) || 0
    };
  }

  function deviceLabel(ua) {
    ua = String(ua || '');
    var browser = 'Browser';
    if (/Edg\//.test(ua)) browser = 'Edge';
    else if (/Chrome\//.test(ua)) browser = 'Chrome';
    else if (/Firefox\//.test(ua)) browser = 'Firefox';
    else if (/Safari\//.test(ua)) browser = 'Safari';
    var os = '';
    if (/Windows/.test(ua)) os = 'Windows';
    else if (/Android/.test(ua)) os = 'Android';
    else if (/iPhone|iPad/.test(ua)) os = 'iOS';
    else if (/Mac OS X/.test(ua)) os = 'macOS';
    else if (/Linux/.test(ua)) os = 'Linux';
    return os ? browser + ' / ' + os : browser;
  }

  function adaptListeners(list) {
    return list.map(function (l) {
      return { id: l.id, device: deviceLabel(l.userAgent), ip: l.ip, mode: l.mode, joinedAt: l.joinedAt, lastSeen: l.lastSeen, userAgent: l.userAgent };
    });
  }

  function applyStatus(s) {
    var prev = state.current;
    var next = adaptCurrent(s.current);
    if (prev && next.trackId && prev.trackId === next.trackId && prev.playing && next.playing) {
      var localElapsed = (Number(prev.offsetSec) || 0) + (Date.now() - (prev.startedAt || Date.now())) / 1000;
      if (Math.abs(localElapsed - next.offsetSec) < 2.5) {
        next.offsetSec = prev.offsetSec;
        next.startedAt = prev.startedAt;
      }
    }
    state.current = next;
    state.queue = (s.queue || []).map(function (e) {
      return {
        trackId: e.trackId, title: e.title || '', artist: e.artist || '', album: e.album || '',
        durationMs: Number(e.durationMs) || 0
      };
    });
    state.cacheInfo = s.cache || null;
    state.playCount = Number(s.shuffleCount) || 0;
    adminState.prefetch = null;
  }

  async function refreshPlaylists() {
    var res = await api('/api/admin/playlists');
    var list = res.playlists || [];
    var details = await Promise.all(list.map(function (p) {
      return api('/api/admin/playlists/' + p.id + '/items').then(function (r) { return r.items || []; }).catch(function () { return []; });
    }));
    var byID = {};
    list.forEach(function (p, i) { byID[p.id] = details[i]; });
    state.playlists = adaptPlaylistList(list, byID);
    if (ui.playlistId && !playlistById(ui.playlistId)) ui.playlistId = state.playlists[0] ? state.playlists[0].id : null;
  }

  async function refreshDirs() {
    var res = await api('/api/admin/dirs');
    state.dirs = adaptDirs(res.dirs || []);
    if (!state.dirs.some(function (d) { return d.id === ui.libraryDir; })) {
      ui.libraryDir = state.dirs[0] ? state.dirs[0].id : '';
    }
  }

  var TRACK_PAGE_SIZE = 500;
  var TRACK_FETCH_MAX = 5000;

  async function fetchAllTracks(query) {
    var q = query ? '&q=' + encodeURIComponent(query) : '';
    var first = await api('/api/admin/tracks?limit=' + TRACK_PAGE_SIZE + '&offset=0' + q);
    var tracks = first.tracks || [];
    var total = first.total || tracks.length;
    var limit = Math.min(total, TRACK_FETCH_MAX);
    if (tracks.length < limit) {
      var offsets = [];
      for (var offset = TRACK_PAGE_SIZE; offset < limit; offset += TRACK_PAGE_SIZE) offsets.push(offset);
      var pages = await Promise.all(offsets.map(function (offset) {
        return api('/api/admin/tracks?limit=' + TRACK_PAGE_SIZE + '&offset=' + offset + q);
      }));
      pages.forEach(function (page) { tracks = tracks.concat(page.tracks || []); });
    }
    return { tracks: tracks.map(adaptTrack), total: total, truncated: total > TRACK_FETCH_MAX };
  }

  async function refreshTracks() {
    var res = await fetchAllTracks('');
    state.tracks = res.tracks;
    state.tracksTotal = res.total;
    state.tracksTruncated = res.truncated;
  }

  async function refreshStatus() {
    applyStatus(await api('/api/admin/queue'));
  }

  async function refreshJobs() {
    var res = await api('/api/admin/import/status');
    state.incoming = (res.jobs || []).map(adaptJob);
    adminState.lastImport = Date.now();
    adminState.importSig = state.incoming.map(function (j) { return j.jobId + ':' + j.status + ':' + fmtPct(j.progress); }).join('|');
  }

  async function refreshIncomingFiles() {
    var res = await api('/api/admin/import/incoming');
    state.incomingFiles = (res.files || []).map(adaptIncomingFile);
  }

  async function refreshListeners() {
    var res = await api('/api/admin/listeners');
    state.adminListeners = adaptListeners(res.listeners || []);
    state.listenersCount = state.adminListeners.length;
    adminState.lastListeners = Date.now();
  }

  async function refreshTransfers() {
    var res = await api('/api/admin/transfers', { timeoutMs: 12000 });
    state.transfers = res.items || [];
    state.transfersSummary = res.summary || { pending: 0, running: 0, failed: 0, done: 0 };
    state.transfersPaused = !!res.paused;
    adminState.lastTransfers = Date.now();
    var active = ((state.transfersSummary.pending || 0) + (state.transfersSummary.running || 0)) > 0;
    if (adminState.transferActive && !active) {
      await refreshTracks();
      await refreshCleanup().catch(function () {});
      if (routeName() === 'admin/storage') renderStoragePage();
    }
    adminState.transferActive = active;
    applyTransfers();
  }

  async function refreshSettingsOnly() {
    var res = await api('/api/admin/settings');
    adaptSettings(res.settings || {});
    state.lowMemory = res.lowMemory || { active: false, memoryLimitBytes: 0 };
    applyAppearance();
    adminState.settingsBaseline = settingsPayload();
  }

  async function refreshAdmin() {
    var results = await Promise.all([
      api('/api/admin/dirs'), fetchAllTracks(''), api('/api/admin/queue'),
      api('/api/admin/import/status'), api('/api/admin/listeners'), api('/api/admin/settings'),
      api('/api/admin/import/incoming')
    ]);
    state.dirs = adaptDirs(results[0].dirs || []);
    state.tracks = results[1].tracks;
    state.tracksTotal = results[1].total;
    state.tracksTruncated = results[1].truncated;
    applyStatus(results[2]);
    state.incoming = (results[3].jobs || []).map(adaptJob);
    state.incomingFiles = (results[6].files || []).map(adaptIncomingFile);
    state.adminListeners = adaptListeners(results[4].listeners || []);
    state.listenersCount = state.adminListeners.length;
    adaptSettings(results[5].settings || {});
    state.lowMemory = results[5].lowMemory || state.lowMemory || { active: false, memoryLimitBytes: 0 };
    await refreshPlaylists();
    if (!state.dirs.some(function (d) { return d.id === ui.libraryDir; })) {
      ui.libraryDir = state.dirs[0] ? state.dirs[0].id : '';
    }
    adminState.importSig = state.incoming.map(function (j) { return j.jobId + ':' + j.status + ':' + fmtPct(j.progress); }).join('|');
    adminState.lastImport = Date.now();
    adminState.lastListeners = Date.now();
    adminState.queueSig = queueSignature();
    applyAppearance();
    adminState.settingsBaseline = settingsPayload();
  }

  function queueSignature() {
    var cur = state.current || {};
    return [cur.trackId || '', cur.playing ? '1' : '0', Number(state.playCount) || 0,
      state.queue.map(function (e) { return e.trackId; }).join(',')].join('|');
  }

  async function pollAdmin() {
    var r = routeName();
    try {
      if (r === 'admin/queue' && Date.now() - (adminState.lastQueue || 0) > 1800) {
        adminState.lastQueue = Date.now();
        var status = await api('/api/admin/queue');
        if (routeName() !== 'admin/queue') return;
        applyStatus(status);
        if (Date.now() - (adminState.lastListeners || 0) > 1800) {
          await refreshListeners();
          updateOnlineCount();
        }
        if (ui.queueDragging || document.querySelector('#veil-root .veil')) return;
        var sig = queueSignature();
        if (sig !== adminState.queueSig) {
          renderQueue();
        } else {
          updateOnlineCount();
          updateCacheIndicators();
        }
        return;
      }
      if (r === 'admin/import' && Date.now() - adminState.lastImport > 900) {
        var res = await api('/api/admin/import/status');
        var jobs = (res.jobs || []).map(adaptJob);
        var sig = jobs.map(function (j) { return j.jobId + ':' + j.status + ':' + fmtPct(j.progress); }).join('|');
        adminState.lastImport = Date.now();
        state.incoming = jobs;
        if (sig !== adminState.importSig && routeName() === 'admin/import' && ui.importTab === 'jobs' && !document.querySelector('#veil-root .veil')) {
          adminState.importSig = sig;
          renderImport();
        }
        return;
      }
      if (r === 'admin/storage' && Date.now() - adminState.lastTransfers > 1500) {
        await refreshTransfers();
        return;
      }
      if (r.indexOf('admin') === 0 && Date.now() - adminState.lastListeners > 1800) {
        await refreshListeners();
        updateOnlineCount();
      }
    } catch (e) {
      if (e.status === 401) {
        state.loggedIn = false;
        navigate('/admin/login');
      }
    }
  }

  function settingsPayload() {
    var s = state.settings;
    return {
      brand: state.brand || s.brand || DEFAULT_BRAND,
      pageInfo: s.aboutMarkdown || '',
      language: s.language, timezone: s.timezone || 'UTC', bitrate: s.bitrate, cacheSeconds: s.cacheSeconds, cacheExtended: !!s.cacheExtended, cacheMode: s.cacheMode,
      playPasswordOn: !!s.playPasswordOn, autoShuffle: !!s.autoShuffle,
      shuffleResetOnQueueChange: s.shuffleResetOnQueueChange !== false, shuffleAfter: Math.max(0, Math.min(9999, Number(s.shuffleAfter) || 0)),
      keepOriginal: !!s.keepOriginal, keepOriginalStorage: s.keepOriginalStorage || 'local',
      lowMemory: {
        sequentialImport: !!(s.lowMemory || {}).sequentialImport,
        weakPasswordHash: !!(s.lowMemory || {}).weakPasswordHash,
        limitGoMemory: !!(s.lowMemory || {}).limitGoMemory,
        ffmpegSingleThread: !!(s.lowMemory || {}).ffmpegSingleThread,
        serialUploads: !!(s.lowMemory || {}).serialUploads,
        compactSqlite: !!(s.lowMemory || {}).compactSqlite
      },
      displayOrder: s.displayOrder, libraryColumns: s.libraryColumns, originalsColumns: s.originalsColumns,
      motion: s.motion !== false, showAdmin: s.showAdmin !== false,
      idleWakePx: s.idleWakePx, sidebarWidth: s.sidebarWidth, dock: s.dock,
      appearance: {
        mode: s.appearance.mode,
        font: {
          source: s.appearance.font.source,
          url: s.appearance.font.url || '',
          family: s.appearance.font.family || DEFAULT_FONT_FAMILY,
          fileName: s.appearance.font.fileName || ''
        },
        artwork: s.appearance.artwork || '',
        favicon: {
          icon64: (s.appearance.favicon || {}).icon64 || '',
          icon128: (s.appearance.favicon || {}).icon128 || '',
          icon300: (s.appearance.favicon || {}).icon300 || ''
        },
        dark: s.appearance.dark,
        light: s.appearance.light
      }
    };
  }

  function settingsDiff(next, base) {
    if (!base || typeof next !== 'object' || next === null) return next;
    var out = {};
    Object.keys(next).forEach(function (key) {
      var value = next[key];
      var before = base[key];
      if (value && typeof value === 'object' && !Array.isArray(value) && before && typeof before === 'object' && !Array.isArray(before)) {
        var nested = settingsDiff(value, before);
        if (nested && Object.keys(nested).length) out[key] = nested;
      } else if (JSON.stringify(value) !== JSON.stringify(before)) {
        out[key] = value;
      }
    });
    return out;
  }

  async function persistSettingsNow() {
    if (!state.loggedIn) return false;
    if (adminState.settingsSaving) {
      adminState.settingsPending = true;
      while (adminState.settingsSaving) await sleep(25);
    }
    var payload = settingsPayload();
    var diff = adminState.settingsBaseline ? settingsDiff(payload, adminState.settingsBaseline) : payload;
    if (!Object.keys(diff).length) return true;
    adminState.settingsSaving = true;
    adminState.settingsPending = false;
    var version = ++adminState.settingsVersion;
    try {
      var res = await api('/api/admin/settings', { method: 'PATCH', body: diff });
      adminState.settingsBaseline = payload;
      if (version === adminState.settingsVersion && res && res.settings) {
        if (!Object.keys(settingsDiff(settingsPayload(), payload)).length) {
          adaptSettings(res.settings);
          applyAppearance();
        }
      }
      return true;
    } catch (e) {
      notifyError(e);
      if (version === adminState.settingsVersion) {
        try { await refreshSettingsOnly(); } catch (e2) { /* 保持当前界面 */ }
        if (routeName() === 'admin/settings') renderSettings();
      }
      return false;
    } finally {
      adminState.settingsSaving = false;
      if (adminState.settingsPending) {
        adminState.settingsPending = false;
        scheduleSettingsSave();
      }
    }
  }

  function flushSettingsOnHide() {
    if (!state.loggedIn || !adminState.settingsBaseline) return;
    var diff = settingsDiff(settingsPayload(), adminState.settingsBaseline);
    if (!Object.keys(diff).length) return;
    try {
      fetch('/api/admin/settings', {
        method: 'PATCH',
        credentials: 'same-origin',
        keepalive: true,
        headers: { 'Content-Type': 'application/json', 'X-TMR-CSRF': '1' },
        body: JSON.stringify(diff)
      });
    } catch (e) { /* 页面隐藏时尽力保存 */ }
  }

  function scheduleSettingsSave() {
    clearTimeout(adminState.settingsTimer);
    adminState.settingsTimer = setTimeout(function () { persistSettingsNow(); }, 250);
  }

  async function savePlayPassword(value) {
    if (!value) return;
    try {
      await api('/api/admin/play-password', { method: 'POST', body: { password: value } });
      state.settings.playPasswordOn = true;
      toast(tr('settings.m194'));
      if (routeName() === 'admin/settings') renderSettings();
    } catch (e) {
      notifyError(e);
    }
  }

  document.addEventListener('change', function (e) {
    var t = e.target;
    if (!t || !t.hasAttribute) return;
    if (t.hasAttribute('data-setting')) {
      var key = t.getAttribute('data-setting');
      if ((key === 'cacheSeconds' || key === 'cacheExtended') && $('#veil-root .veil')) return;
      if (key === 'playPassword') {
        savePlayPassword(t.value);
        t.value = '';
        return;
      }
      if (key === 'lowMemory.weakPasswordHash' && t.checked) {
        confirmBox(tr('settings.m270'), tr('settings.m283'), tr('settings.m284'), false, function (ok) {
          if (!ok) {
            t.checked = false;
            settingsPathSet(key, false);
          }
          scheduleSettingsSave();
        });
        return;
      }
      if ($('#veil-root .veil') && modalContains(t)) return;
      scheduleSettingsSave();
      return;
    }
    if (t.hasAttribute('data-brand')) scheduleSettingsSave();
  });

  /* ---------- 队列动作 ---------- */

  async function queueReplace(items) {
    try {
      await api('/api/admin/queue', {
        method: 'PATCH',
        body: { items: items.map(function (e) { return { trackId: e.trackId, title: e.title || '', artist: e.artist || '', album: e.album || '' }; }) }
      });
      await refreshStatus();
      render();
    } catch (e) { notifyError(e); }
  }

  async function queueStart() {
    try {
      await api('/api/admin/queue/play', { method: 'POST', body: {} });
      await refreshStatus();
      render();
    } catch (e) { notifyError(e); }
  }

  function queueStop() {
    confirmBox(tr('playback.m004'), tr('playback.m005'), tr('playback.m006'), true, function (ok) {
      if (!ok) return;
      api('/api/admin/queue/stop', { method: 'POST', body: {} }).then(refreshStatus).then(function () {
        toast(tr('playback.m007'));
        render();
      }).catch(function (e) { notifyError(e); });
    });
  }

  async function queueAdd(entries) {
    if (!entries || !entries.length) return;
    try {
      await api('/api/admin/queue/append', { method: 'POST', body: { trackIds: entries.map(function (e) { return e.trackId; }) } });
      await refreshStatus();
      render();
    } catch (e) { notifyError(e); }
  }

  async function queueRemoveAt(idx) {
    var items = state.queue.slice();
    items.splice(idx, 1);
    await queueReplace(items);
  }

  async function queueMove(idx, delta) {
    var to = idx + delta;
    if (to < 0 || to >= state.queue.length) return;
    var items = state.queue.slice();
    var item = items.splice(idx, 1)[0];
    items.splice(to, 0, item);
    await queueReplace(items);
  }

  async function resetQueueShuffle() {
    try {
      await api('/api/admin/queue/reset-shuffle', { method: 'POST', body: {} });
      await refreshStatus();
      if (routeName() === 'admin/queue') renderQueue();
      toast(tr('queue.resetProgressDone'));
    } catch (e) { notifyError(e); }
  }

  async function queueShuffle() {
    if (state.queue.length < 2) { toast(tr('queue.m040')); return; }
    try {
      await api('/api/admin/queue/shuffle', { method: 'POST', body: {} });
      await refreshStatus();
      toast(tr('queue.m041'));
      render();
    } catch (e) { notifyError(e); }
  }

  function queueClear() {
    confirmBox(tr('queue.m042'), tr('queue.m043'), tr('queue.m044'), true, function (ok) {
      if (!ok) return;
      api('/api/admin/queue/clear', { method: 'POST', body: {} }).then(refreshStatus).then(function () {
        toast(tr('queue.m045'));
        render();
      }).catch(function (e) { notifyError(e); });
    });
  }

  async function queueAddPlaylist(pid) {
    var pl = playlistById(Number(pid)) || playlistById(pid);
    if (!pl || !pl.items.length) { toast(tr('queue.m030')); return; }
    try {
      await api('/api/admin/queue/append', { method: 'POST', body: { playlistId: pl.id } });
      await refreshStatus();
      closeModal();
      toast(tr('queue.m031') + ' ' + pl.items.length + ' ' + tr('queue.m032'));
      render();
    } catch (e) { notifyError(e); }
  }

  function bindQueueDrag() {
    var row = $('.queue-row');
    if (!row || !window.Sortable) return;
    var host = row.parentElement;
    if (!host) return;
    Sortable.create(host, {
      animation: 150,
      draggable: '.queue-row',
      filter: 'button',
      delay: 260,
      delayOnTouchOnly: true,
      touchStartThreshold: 4,
      onStart: function () { ui.queueDragging = true; },
      onEnd: function (evt) {
        ui.queueDragging = false;
        if (evt.oldIndex === evt.newIndex) return;
        var info = pageInfo('queue', state.queue.length);
        var from = info.start + evt.oldIndex;
        var to = info.start + evt.newIndex;
        var items = state.queue.slice();
        var item = items.splice(from, 1)[0];
        if (!item) return;
        items.splice(to, 0, item);
        queueReplace(items);
      }
    });
  }

  function queueCacheText() {
    var info = state.cacheInfo;
    var pos = info && info.position;
    if (!pos) return cacheHint();
    return tr('queue.m049', {
      title: pos.title || '',
      time: fmtDur2((Number(pos.offsetMs) || 0) / 1000),
      sec: Math.round((Number(pos.behindMs) || cacheTotalSec() * 1000) / 1000)
    });
  }

  function tick() {
    updateCacheIndicators();
    if (routeName() !== 'admin/queue' || !state.current || !state.current.trackId || !state.current.playing) return;
    var duration = (Number(state.current.durationMs) || 0) / 1000;
    if (duration <= 0) return;
    var elapsed = Math.min(duration, (Number(state.current.offsetSec) || 0) + (Date.now() - (state.current.startedAt || Date.now())) / 1000);
    var bar = $('[data-live-progress]');
    if (bar) bar.style.width = Math.min(100, elapsed / duration * 100) + '%';
    var label = $('[data-live-cur]');
    if (label) label.textContent = fmtDur(elapsed);
  }

  /* ---------- 播放列表动作 ---------- */

  async function createPlaylist() {
    var name = (($('#pn') || {}).value || '').trim();
    if (!name) { $('#pe').textContent = tr('playlists.m023'); return; }
    try {
      var res = await api('/api/admin/playlists', { method: 'POST', body: { name: name } });
      await refreshPlaylists();
      ui.playlistId = res.playlist ? res.playlist.id : (state.playlists[0] && state.playlists[0].id);
      closeModal();
      toast(tr('playlists.m024'));
      render();
    } catch (e) { $('#pe').textContent = e.message; }
  }

  async function plAddOk() {
    var pl = playlistById(ui.playlistId);
    if (!pl) return;
    collectPlAddPicks();
    var ids = Object.keys(ui.plAddPicks);
    if (!ids.length) { closeModal(); return; }
    var skip = $('#pl-add-skip');
    try {
      var res = await api('/api/admin/playlists/' + pl.id + '/items', {
        method: 'POST', body: { trackIds: ids, skipDuplicates: !skip || !!skip.checked }
      });
      await refreshPlaylists();
      closeModal();
      var extra = res.skipped ? commaSep() + tr('playlists.m079', { n: res.skipped }) : '';
      toast(tr('playlists.m038') + ' ' + (res.added || 0) + ' ' + tr('playlists.m039') + extra);
      render();
    } catch (e) { notifyError(e); }
  }

  function plToQueue() {
    if (!ui.playlistId) { toast(tr('playlists.m040')); return; }
    queueAddPlaylist(ui.playlistId);
  }

  async function savePlMore(idx) {
    var pl = playlistById(ui.playlistId);
    if (!pl || !pl.items[idx]) return;
    var it = pl.items[idx];
    if (!it.id) { toast(tr('settings.m195')); return; }
    try {
      await api('/api/admin/playlists/' + pl.id + '/items/' + it.id, {
        method: 'PATCH',
        body: {
          aliasTitle: ($('#pm-alias-title').value || '').trim(),
          aliasArtist: ($('#pm-alias-artist').value || '').trim(),
          aliasAlbum: ($('#pm-alias-album').value || '').trim(),
          showTitle: true,
          showArtist: true,
          showAlbum: false
        }
      });
      await refreshPlaylists();
      closeModal();
      toast(tr('playlists.m058'));
      render();
    } catch (e) { notifyError(e); }
  }

  async function removePlItem(idx) {
    var pl = playlistById(ui.playlistId);
    if (!pl || !pl.items[idx]) return;
    var it = pl.items[idx];
    try {
      await api('/api/admin/playlists/' + pl.id + '/items/' + it.id, { method: 'DELETE' });
      pl.items.splice(idx, 1);
      closeModal();
      toast(tr('playlists.m059'));
      render();
    } catch (e) { notifyError(e); }
  }

  function selectedPlItemIDs() {
    return Object.keys(ui.plSelected).map(Number).filter(function (n) { return !isNaN(n); });
  }

  function removePlSelection() {
    var ids = selectedPlItemIDs();
    if (!ids.length) return;
    confirmBox(tr('playlists.m066'), tr('playlists.m069', { n: ids.length }), tr('playlists.m070'), true, function (ok) {
      if (!ok) return;
      var pl = playlistById(ui.playlistId);
      if (!pl) return;
      api('/api/admin/playlists/' + pl.id + '/items/remove', { method: 'POST', body: { itemIds: ids } }).then(function (res) {
        ui.plSelected = {};
        ui.batchMode.pl = false;
        ui.selAnchor.pl = null;
        return refreshPlaylists().then(function () {
          toast(tr('playlists.m071', { n: res.removed || 0 }));
          render();
        });
      }).catch(function (e) { notifyError(e); });
    });
  }

  function openPlTarget(move) {
    openPlaylistTransferPicker(!!move);
  }

  async function doPlTransfer() {
    await submitPlaylistPicker();
  }

  async function plMove(idx, delta) {
    var pl = playlistById(ui.playlistId);
    if (!pl) return;
    var to = idx + delta;
    if (to < 0 || to >= pl.items.length) return;
    var item = pl.items.splice(idx, 1)[0];
    pl.items.splice(to, 0, item);
    try {
      await api('/api/admin/playlists/' + pl.id + '/items', { method: 'PATCH', body: { itemIds: pl.items.map(function (it) { return it.id; }) } });
      render();
    } catch (e) { notifyError(e); await refreshPlaylists(); render(); }
  }

  function syncPlSelection() {
    if (window.Sortable && Sortable.utils) {
      $$('.pl-items .pl-row').forEach(function (row) {
        var itemID = Number(row.getAttribute('data-item-id'));
        if (ui.plSelected[itemID]) Sortable.utils.select(row);
        else Sortable.utils.deselect(row);
      });
    }
    syncSelectionUI('pl');
  }

  function syncPlSelectionAfterSortable() {
    syncSelectionUI('pl');
    // Sortable 在回调后恢复按下时已勾选的 input，微任务中再按状态校正复选框。
    Promise.resolve().then(function () {
      var map = selectionMap('pl');
      selRows('pl').forEach(function (row) {
        var cb = row.querySelector('[data-sel-check]');
        if (cb) cb.checked = !!map[row.getAttribute('data-sel-id')];
      });
    });
  }

  function applyPlSelection(ids, merge) {
    if (!merge) ui.plSelected = {};
    ids.forEach(function (id) { ui.plSelected[Number(id)] = true; });
    syncPlSelection();
  }

  function bindPlaylistDrag() {
    var host = $('.pl-items');
    if (!host || !window.Sortable) return;
    Sortable.create(host, {
      animation: 150,
      draggable: '.pl-row',
      filter: 'button, input, label',
      delay: 260,
      delayOnTouchOnly: true,
      touchStartThreshold: 4,
      multiDrag: !!ui.batchMode.pl,
      selectedClass: 'pl-selected',
      onSelect: function (evt) {
        if (!ui.batchMode.pl) return;
        var id = Number(evt.item.getAttribute('data-item-id'));
        ui.plSelected[id] = true;
        ui.selAnchor.pl = String(id);
        syncPlSelectionAfterSortable();
      },
      onDeselect: function (evt) {
        if (!ui.batchMode.pl) return;
        var id = Number(evt.item.getAttribute('data-item-id'));
        delete ui.plSelected[id];
        if (ui.selAnchor.pl === String(id)) ui.selAnchor.pl = null;
        syncPlSelectionAfterSortable();
      },
      onEnd: function () {
        var pl = playlistById(ui.playlistId);
        if (!pl) return;
        var info = pageInfo('playlistItems', pl.items.length);
        var rows = $$('.pl-items .pl-row');
        if (rows.length !== info.end - info.start) { render(); return; }
        var ids = rows.map(function (row) { return Number(row.getAttribute('data-item-id')); });
        var current = pl.items.map(function (it) { return it.id; });
        var byID = {};
        pl.items.forEach(function (it) { byID[it.id] = it; });
        var reordered = ids.map(function (id) { return byID[id]; }).filter(Boolean);
        var next = pl.items.slice();
        next.splice.apply(next, [info.start, reordered.length].concat(reordered));
        if (next.map(function (it) { return it.id; }).join(',') === current.join(',')) return;
        pl.items = next;
        api('/api/admin/playlists/' + pl.id + '/items', {
          method: 'PATCH', body: { itemIds: pl.items.map(function (it) { return it.id; }) }
        }).then(function () {
          ui.plSelected = {};
          ui.selAnchor.pl = null;
          render();
        }).catch(function (e) {
          notifyError(e);
          refreshPlaylists().then(render);
        });
      }
    });
    if (ui.batchMode.pl && Sortable.utils) {
      $$('.pl-row').forEach(function (row) {
        if (ui.plSelected[Number(row.getAttribute('data-item-id'))]) Sortable.utils.select(row);
      });
    }
  }

  async function pickPlaylistOk() {
    await submitPlaylistPicker();
  }

  /* ---------- 资料库动作 ---------- */

  async function createDir() {
    var name = (($('#dn') || {}).value || '').trim();
    var parentPath = ($('#dp') || {}).value || '';
    if (!name) { $('#de').textContent = tr('library.m067'); return; }
    if (/[\/\\]/.test(name)) { $('#de').textContent = tr('library.m068'); return; }
    var parent = parentPath ? state.dirs.find(function (d) { return d.id === parentPath; }) : defaultLibraryDir();
    if (!parent) { $('#de').textContent = tr('library.m212'); return; }
    try {
      var res = await api('/api/admin/dirs', { method: 'POST', body: { name: name, parentId: parent.dirId } });
      state.dirs = adaptDirs((await api('/api/admin/dirs')).dirs || []);
      ui.libraryDir = res.dir ? res.dir.path : name;
      closeModal();
      toast(tr('library.m070') + ' ' + ui.libraryDir);
      render();
    } catch (e) { $('#de').textContent = e.message; }
  }

  function dirSubtree(path) {
    var out = {};
    state.dirs.forEach(function (d) {
      if (d.id === path || d.id.indexOf(path + '/') === 0) out[d.id] = true;
    });
    return out;
  }

  function openDirMore(path) {
    var dir = state.dirs.filter(function (d) { return d.id === path; })[0];
    if (!dir) return;
    ui.dirModalId = path;
    var blocked = dirSubtree(path);
    var parents = (!dir.parent ? '<option value="" selected>' + tr('library.m213') + '</option>' : '') + state.dirs.filter(function (d) { return !blocked[d.id]; }).map(function (d) {
      return '<option value="' + esc(d.id) + '"' + (d.id === (dir.parent || '') ? ' selected' : '') + '>' + esc(d.id) + '</option>';
    }).join('');
    openModal(
      modalHead(tr('library.m093'), path) +
      '<div class="modal-body">' +
      '<div class="field"><label for="dir-name">' + tr('library.m061') + '</label><input class="input" id="dir-name" value="' + esc(dir.name) + '"' + (dir.system ? ' disabled' : '') + '>' +
      (dir.system ? '<span class="hint">' + tr('library.m170') + '</span>' : '') + '</div>' +
      '<div class="field"><label for="dir-parent">' + tr('library.m063') + '</label><select class="select" id="dir-parent"' + (dir.system ? ' disabled' : '') + '>' + parents + '</select></div>' +
      '<div class="row" style="margin-top:6px"><button class="btn btn-sm" data-action="dir-new-child">' + icon('plus') + tr('library.m094') + '</button><span class="grow"></span>' + (dir.system ? '' : '<button class="btn btn-sm btn-danger" data-action="dir-delete-open">' + icon('trash') + tr('library.m095') + '</button>') + '</div>' +
      '<p class="hint" id="dir-modal-error" style="color:var(--danger);min-height:16px"></p>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m065') + '</button>' + (dir.system ? '' : '<button class="btn btn-primary" data-action="dir-move-save">' + tr('library.m146') + '</button>') + '</div>',
      false,
      dir.system ? null : { draft: true }
    );
  }

  async function saveDirMove() {
    var path = ui.dirModalId;
    var dir = state.dirs.filter(function (d) { return d.id === path; })[0];
    if (!dir) return;
    var name = (($('#dir-name') || {}).value || '').trim();
    var parentPath = ($('#dir-parent') || {}).value || '';
    var parent = parentPath ? state.dirs.filter(function (d) { return d.id === parentPath; })[0] : null;
    if (!name) { $('#dir-modal-error').textContent = tr('library.m067'); return; }
    try {
      var res = await api('/api/admin/dirs/' + dir.dirId, { method: 'PATCH', body: { name: name, parentId: parent ? parent.dirId : null } });
      await Promise.all([refreshDirs(), refreshTracks()]);
      ui.libraryDir = res.dir ? res.dir.path : path;
      closeModal();
      toast(tr('library.m096'));
      render();
    } catch (e) {
      var error = $('#dir-modal-error');
      if (error) error.textContent = e.message;
    }
  }

  function openDirDelete(path) {
    var dir = state.dirs.filter(function (d) { return d.id === path; })[0];
    if (!dir || dir.system) return;
    ui.dirModalId = path;
    var subtree = dirSubtree(path);
    var dirCount = Object.keys(subtree).length;
    var trackCount = state.tracks.filter(function (t) { return subtree[t.dir]; }).length;
    var targets = state.dirs.filter(function (d) { return !subtree[d.id]; }).map(function (d) {
      return '<option value="' + esc(d.id) + '">' + esc(d.id) + '</option>';
    }).join('');
    openModal(
      modalHead(tr('library.m095'), tr('library.m097', { dirs: dirCount, tracks: trackCount })) +
      '<div class="modal-body">' +
      '<p class="hint">' + tr('library.m098') + '</p>' +
      '<div class="field"><label for="dir-del-target">' + tr('library.m099') + '</label><select class="select" id="dir-del-target"><option value="">' + tr('library.m100') + '</option>' + targets + '</select></div>' +
      '<div class="field"><label for="dir-del-new">' + tr('library.m101') + '</label><div class="row"><input class="input" id="dir-del-new" placeholder="' + tr('library.m102') + '"><button class="btn btn-sm" data-action="dir-del-create">' + tr('library.m103') + '</button></div></div>' +
      '<p class="hint" id="dir-del-error" style="color:var(--danger);min-height:16px"></p>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn" data-action="dir-delete-merge">' + tr('library.m104') + '</button><button class="btn btn-danger" data-action="dir-delete-all">' + tr('library.m105') + '</button></div>',
      false,
      { draft: true }
    );
  }

  async function createDirDeleteTarget() {
    var parentPath = ui.dirModalId;
    var name = (($('#dir-del-new') || {}).value || '').trim();
    if (!name) { $('#dir-del-error').textContent = tr('library.m067'); return; }
    var base = defaultLibraryDir();
    if (!base) { $('#dir-del-error').textContent = tr('library.m212'); return; }
    try {
      var res = await api('/api/admin/dirs', { method: 'POST', body: { name: name, parentId: base.dirId } });
      await refreshDirs();
      openDirDelete(parentPath);
      var select = $('#dir-del-target');
      if (select && res.dir) select.value = res.dir.path;
      toast(tr('library.m106'));
    } catch (e) {
      var error = $('#dir-del-error');
      if (error) error.textContent = e.message;
    }
  }

  async function doDirDelete(mode) {
    var path = ui.dirModalId;
    var dir = state.dirs.filter(function (d) { return d.id === path; })[0];
    if (!dir) return;
    var targetPath = mode === 'merge' ? (($('#dir-del-target') || {}).value || '') : '';
    var target = targetPath ? state.dirs.filter(function (d) { return d.id === targetPath; })[0] : null;
    if (mode === 'merge' && !target) { $('#dir-del-error').textContent = tr('library.m100'); return; }
    try {
      var query = '?mode=' + mode + (target ? '&targetId=' + target.dirId : '');
      var res = await api('/api/admin/dirs/' + dir.dirId + query, { method: 'DELETE' });
      ui.selected = {};
      closeModal();
      await refreshAdmin();
      if (mode === 'merge' && target) ui.libraryDir = target.path;
      toast(mode === 'merge' ? tr('library.m107', { n: res.count || 0 }) : tr('library.m108', { n: res.count || 0 }));
      render();
      maybeOpenRemoteCleanup();
    } catch (e) {
      var error = $('#dir-del-error');
      if (error) error.textContent = e.message;
    }
  }

  async function saveLibMeta(id) {
    var t = trackById(id);
    if (!t) return;
    var title = ($('#lm-title').value || '').trim();
    if (!title) { toast(tr('library.m081')); return; }
    try {
      await api('/api/admin/tracks/' + id, {
        method: 'PATCH',
        body: { title: title, artist: ($('#lm-artist').value || '').trim(), album: ($('#lm-album').value || '').trim() }
      });
      await refreshTracks();
      closeModal();
      toast(tr('library.m082'));
      render();
    } catch (e) { notifyError(e); }
  }

  function chooseOriginalUpload(id) {
    var input = document.createElement('input');
    input.type = 'file';
    input.accept = 'audio/*';
    input.addEventListener('change', function () {
      var file = (input.files || [])[0];
      if (!file) return;
      uploadOriginalFile(id, file);
    });
    input.click();
  }

  async function uploadOriginalFile(id, file) {
    try {
      var info = ui.originalInfo;
      if (!info || info.trackId !== id) {
        info = (await api('/api/admin/tracks/' + id + '/original')).original;
        ui.originalInfo = info;
      }
      var form = new FormData();
      form.append('file', file, file.name);
      var prep = await api('/api/admin/tracks/' + id + '/original/prepare', { method: 'POST', body: form });
      ui.originalPrep = { trackId: id, prep: prep };
      if (info && info.originalKept && info.sourceSha256 && info.sourceSha256 !== prep.sha256) {
        openReplaceOriginalConfirm(info, prep);
        return;
      }
      await commitPreparedOriginal();
    } catch (e) { notifyError(e); }
  }

  function openReplaceOriginalConfirm(info, prep) {
    var meta = prep.metadata || {};
    openModal(
      modalHead(tr('library.m126'), tr('library.m127')) +
      '<div class="modal-body">' +
      '<p class="hint">' + tr('library.m128') + '</p>' +
      '<div class="kv-list">' +
      '<div class="kv-row"><span>' + tr('library.m129') + '</span><b class="mono">' + esc(info.sourceSha256 || '-') + '</b></div>' +
      '<div class="kv-row"><span>' + tr('library.m130') + '</span><b class="mono">' + esc(prep.sha256 || '-') + '</b></div>' +
      '<div class="kv-row"><span>' + tr('library.m117') + '</span><b>' + esc(prep.originalName || '-') + '</b></div>' +
      '<div class="kv-row"><span>' + tr('library.m131') + '</span><b>' + esc([meta.title || '-', meta.artist || '-', meta.album || '-'].join(' / ')) + '</b></div>' +
      '</div></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-danger" data-action="orig-replace-confirm">' + tr('library.m132') + '</button></div>'
    );
  }

  async function commitPreparedOriginal() {
    var pending = ui.originalPrep;
    if (!pending) return;
    try {
      var res = await api('/api/admin/tracks/' + pending.trackId + '/original/commit', { method: 'POST', body: { token: pending.prep.token } });
      ui.originalPrep = null;
      await refreshTracks();
      var track = res && res.track;
      if (track && track.remoteState === 'pending') toast(tr('library.m204'));
      else if (track && track.remoteState === 'failed') toast(track.remoteError || tr('library.m205'));
      else toast(tr('library.m133'));
      openLibMore(pending.trackId);
    } catch (e) { notifyError(e); }
  }

  function removeOriginalAudio(id) {
    confirmBox(tr('library.m124'), tr('library.m134'), tr('library.m124'), true, function (ok) {
      if (!ok) return;
      api('/api/admin/tracks/' + id + '/original', { method: 'DELETE' }).then(function (res) {
        return refreshTracks().then(function () {
          if (res && res.warning) {
            toast(res.warning);
            maybeOpenRemoteCleanup();
          } else {
            toast(tr('library.m135'));
          }
          openLibMore(id);
        });
      }).catch(function (e) { notifyError(e); });
    });
  }

  function sameMetadata(a, b) {
    return String(a.title || '').trim() === String(b.title || '').trim() &&
      String(a.artist || '').trim() === String(b.artist || '').trim() &&
      String(a.album || '').trim() === String(b.album || '').trim();
  }

  function retranscodeHead(sub) {
    return modalHead(tr('library.m153'), sub || tr('library.m180'));
  }

  function queuedTracksAmong(ids) {
    return ids.filter(function (id) {
      return state.queue.some(function (e) { return e.trackId === id; });
    });
  }

  function guardQueueForRetranscode(ids, next) {
    var queued = queuedTracksAmong(ids);
    if (!queued.length) { next(); return; }
    ui.retransQueue = { ids: ids, queued: queued, next: next };
    var names = queued.map(function (id) {
      var t = trackById(id);
      return t ? t.title : id;
    });
    openModal(
      retranscodeHead(tr('library.m200')) +
      '<div class="modal-body"><p class="hint">' + esc(tr('library.m201', { names: names.join(listSep()) })) + '</p></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-primary" data-action="retrans-queue-remove">' + tr('library.m202') + '</button></div>'
    );
  }

  async function retransQueueRemove() {
    var info = ui.retransQueue;
    if (!info) return;
    try {
      var items = state.queue.filter(function (e) { return info.queued.indexOf(e.trackId) < 0; });
      await api('/api/admin/queue', {
        method: 'PATCH',
        body: { items: items.map(function (e) { return { trackId: e.trackId, title: e.title || '', artist: e.artist || '', album: e.album || '' }; }) }
      });
      await refreshStatus();
      ui.retransQueue = null;
      closeModal();
      toast(tr('library.m203', { n: info.queued.length }));
      info.next();
    } catch (e) { notifyError(e); }
  }

  function transcodeBusy() {
    return Object.keys(ui.transcodePending).length > 0;
  }

  async function pollTranscodes() {
    if (ui.transcodePolling || !transcodeBusy()) return;
    ui.transcodePolling = true;
    try {
      var res = await api('/api/admin/import/status');
      var jobs = res.jobs || [];
      var active = {};
      jobs.forEach(function (j) {
        if (!j.trackId || !ui.transcodePending[j.trackId]) return;
        if (j.status === 'pending' || j.status === 'probing' || j.status === 'transcoding' || j.status === 'paused') {
          active[j.trackId] = true;
        }
      });
      var before = transcodeBusy();
      var changed = false;
      Object.keys(ui.transcodePending).forEach(function (id) {
        if (!active[id]) { delete ui.transcodePending[id]; changed = true; }
      });
      if (changed) {
        if (before && !transcodeBusy()) {
          await Promise.all([refreshTracks(), refreshPlaylists()]);
          if (routeName() === 'admin/library' || routeName() === 'admin/playlists') render();
        }
      }
    } catch (e) {
      // 轮询失败时保留锁定状态，等待下一次重试。
    } finally {
      ui.transcodePolling = false;
    }
  }

  function retranscodeTrack(id) {
    guardQueueForRetranscode([id], function () { retranscodeTrackForm(id); });
  }

  async function retranscodeTrackForm(id) {
    var track = trackById(id);
    if (!track) return;
    if (!track.originalKept) {
      toast(tr('library.m193'));
      return;
    }
    var original = null;
    try {
      var res = await api('/api/admin/tracks/' + id + '/original/metadata');
      original = res.metadata || {};
    } catch (e) {
      original = null;
    }
    var current = { title: track.title, artist: track.artist, album: track.album };
    var conflict = !!original && !sameMetadata(current, original);
    ui.retransMeta = { id: id, current: current, original: original };
    var body = '';
    if (conflict) {
      body += '<div class="set-block"><h3>' + tr('library.m136') + '</h3><p class="hint">' + tr('library.m137') + '</p></div>';
    }
    body += '<div class="field"><label for="rt-bitrate">' + tr('library.m179') + '</label><select class="select" id="rt-bitrate">' + bitrateOptionsHTML(state.settings.bitrate) + '</select></div>';
    if (conflict) {
      body += '<div class="kv-list">' +
        '<div class="kv-row"><span>' + tr('library.m138') + '</span><b>' + esc(current.title || '-') + '</b></div>' +
        '<div class="kv-row"><span>' + tr('library.m139') + '</span><b>' + esc(current.artist || '-') + '</b></div>' +
        '<div class="kv-row"><span>' + tr('library.m140') + '</span><b>' + esc(current.album || '-') + '</b></div>' +
        '<div class="kv-row"><span>' + tr('library.m141') + '</span><b>' + esc(original.title || '-') + '</b></div>' +
        '<div class="kv-row"><span>' + tr('library.m142') + '</span><b>' + esc(original.artist || '-') + '</b></div>' +
        '<div class="kv-row"><span>' + tr('library.m143') + '</span><b>' + esc(original.album || '-') + '</b></div>' +
        '</div>' +
        '<div class="row"><button class="btn btn-sm" data-action="lib-retrans-use-current">' + tr('library.m144') + '</button><button class="btn btn-sm" data-action="lib-retrans-use-original">' + tr('library.m145') + '</button></div>' +
        '<div class="field"><label for="rt-title">' + tr('library.m072') + '</label><input class="input" id="rt-title" value="' + esc(current.title) + '"></div>' +
        '<div class="field"><label for="rt-artist">' + tr('library.m073') + '</label><input class="input" id="rt-artist" value="' + esc(current.artist) + '"></div>' +
        '<div class="field"><label for="rt-album">' + tr('library.m074') + '</label><input class="input" id="rt-album" value="' + esc(current.album) + '"></div>';
    }
    openModal(
      retranscodeHead() +
      '<div class="modal-body">' + body + '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-primary" data-action="lib-retrans-start">' + tr('library.m077') + '</button></div>',
      true,
      { draft: true }
    );
  }

  function fillRetransMeta(which) {
    var data = ui.retransMeta && ui.retransMeta[which];
    if (!data) return;
    if ($('#rt-title')) $('#rt-title').value = data.title || '';
    if ($('#rt-artist')) $('#rt-artist').value = data.artist || '';
    if ($('#rt-album')) $('#rt-album').value = data.album || '';
  }

  function startRetranscodeWithMeta() {
    if (!ui.retransMeta) return;
    var meta = null;
    if ($('#rt-title')) {
      meta = {
        title: (($('#rt-title') || {}).value || '').trim(),
        artist: (($('#rt-artist') || {}).value || '').trim(),
        album: (($('#rt-album') || {}).value || '').trim()
      };
    }
    var bitrate = Number(($('#rt-bitrate') || {}).value) || 0;
    doRetranscode(ui.retransMeta.id, meta, bitrate);
  }

  async function doRetranscode(id, meta, bitrate) {
    try {
      await api('/api/admin/tracks/' + id + '/retranscode', { method: 'POST', body: { metadata: meta, bitrate: bitrate || 0 } });
      ui.retransMeta = null;
      ui.transcodePending[id] = true;
      await Promise.all([refreshTracks(), refreshJobs()]);
      toast(tr('events.m021'));
      closeModal();
      render();
    } catch (e) { notifyError(e); }
  }

  function deleteTrack() {
    var t = trackById(ui.refsTrack);
    if (!t) return;
    var refs = findRefs(t.id);
    if (refs.queue || refs.current || refs.playlists.length) return;
    api('/api/admin/tracks/' + t.id, { method: 'DELETE' }).then(function () {
      state.tracks = state.tracks.filter(function (x) { return x.id !== t.id; });
      delete ui.selected[t.id];
      ui.refsTrack = null;
      closeModal();
      toast(tr('library.m048') + t.title + (isEnglish() ? '"' : '」'));
      render();
      maybeOpenRemoteCleanup();
    }).catch(function (e) { showErrorDetail(e); });
  }

  async function removeRef(kind, pid) {
    var id = ui.refsTrack;
    if (!id) return;
    try {
      if (kind === 'current') {
        await api('/api/admin/queue/stop', { method: 'POST', body: {} });
      }
      if (kind === 'current' || kind === 'queue') {
        var live = await api('/api/admin/queue');
        var items = (live.queue || []).filter(function (e) { return e.trackId !== id; });
        await api('/api/admin/queue', { method: 'PATCH', body: { items: items.map(function (e) { return { trackId: e.trackId }; }) } });
        await refreshStatus();
      } else {
        var pl = playlistById(Number(pid)) || playlistById(pid);
        if (pl) {
          var hits = pl.items.filter(function (it) { return it.trackId === id; });
          for (var i = 0; i < hits.length; i++) {
            await api('/api/admin/playlists/' + pl.id + '/items/' + hits[i].id, { method: 'DELETE' });
          }
          await refreshPlaylists();
        }
      }
      renderRefsModal();
      toast(tr('library.m047'));
    } catch (e) { notifyError(e); }
  }

  /* ---------- 导入动作 ---------- */

  async function refreshImportLists() {
    try {
      await Promise.all([refreshJobs(), refreshIncomingFiles()]);
      if (routeName() === 'admin/import') renderImport();
    } catch (e) { notifyError(e); }
  }

  function selectedJobIDs() {
    return Object.keys(ui.importSelected);
  }

  function selectedIncomingPaths() {
    return Object.keys(ui.incomingSelected);
  }

  function openIncomingDelete() {
    var paths = selectedIncomingPaths();
    if (!paths.length) return;
    confirmBox(tr('import.m088'), tr('import.m089'), tr('import.m090'), true, function (ok) {
      if (ok) doIncomingDelete(paths);
    });
  }

  async function doIncomingDelete(paths) {
    try {
      var res = await api('/api/admin/import/incoming/delete', { method: 'POST', body: { paths: paths } });
      ui.incomingSelected = {};
      ui.batchMode.incoming = false;
      ui.selAnchor.incoming = null;
      await refreshIncomingFiles();
      toast(tr('import.m091') + ' ' + (res.removed || 0) + ' ' + tr('import.m092'));
      render();
    } catch (e) { notifyError(e); }
  }

  function openImportDir() {
    var current = state.dirs.filter(function (d) { return d.id === ui.libraryDir; })[0] || state.dirs[0];
    var selectedID = current ? current.dirId : null;
    var options = state.dirs.map(function (d) {
      return '<option value="' + d.dirId + '"' + (d.dirId === selectedID ? ' selected' : '') + '>' + esc(d.id) + '</option>';
    }).join('');
    openModal(
      modalHead(tr('import.m077'), tr('import.m078')) +
      '<div class="modal-body">' +
      '<div class="field"><label for="import-dir-select">' + tr('import.m079') + '</label><select class="select" id="import-dir-select">' + options + '</select></div>' +
      '<div class="field"><label for="import-dir-new">' + tr('import.m080') + '</label><div class="row"><input class="input" id="import-dir-new" placeholder="' + tr('import.m081') + '"><button class="btn btn-sm" data-action="import-dir-create">' + tr('import.m082') + '</button></div></div>' +
      '<p class="hint" id="import-dir-error" style="color:var(--danger);min-height:16px"></p>' +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('import.m061') + '</button><button class="btn btn-primary" data-action="import-dir-ok">' + tr('import.m028') + '</button></div>',
      false,
      { draft: true }
    );
  }

  async function importCreateDir() {
    var name = (($('#import-dir-new') || {}).value || '').trim();
    var parentID = Number(($('#import-dir-select') || {}).value);
    if (!name) { $('#import-dir-error').textContent = tr('import.m084'); return; }
    var fallback = defaultLibraryDir();
    if (isNaN(parentID) || !state.dirs.some(function (d) { return d.dirId === parentID; })) {
      if (!fallback) { $('#import-dir-error').textContent = tr('library.m212'); return; }
      parentID = fallback.dirId;
    }
    try {
      var res = await api('/api/admin/dirs', { method: 'POST', body: { name: name, parentId: parentID } });
      await refreshDirs();
      openImportDir();
      var select = $('#import-dir-select');
      if (select && res.dir) select.value = String(res.dir.id);
      toast(tr('import.m085'));
    } catch (e) {
      var err = $('#import-dir-error');
      if (err) err.textContent = errorText(e);
    }
  }

  async function startImportScan(dirID) {
    try {
      var res = await api('/api/admin/import/scan', { method: 'POST', body: { dirId: dirID } });
      await Promise.all([refreshJobs(), refreshIncomingFiles()]);
      closeModal();
      ui.importTab = 'jobs';
      ui.importTabAnim = true;
      toast(tr('import.m028b') + ' ' + (res.created || 0) + ' ' + tr('import.m029'));
      render();
    } catch (e) { notifyError(e); }
  }

  function importDirOk() {
    var select = $('#import-dir-select');
    var dirID = Number(select && select.value);
    if (!select || isNaN(dirID)) { $('#import-dir-error').textContent = tr('import.m084'); return; }
    startImportScan(dirID);
  }

  function importStart() {
    if (!state.dirs.length) { toast(tr('import.m077')); return; }
    openImportDir();
  }

  function openImportSettings() {
    ui.importSettingsSnapshot = JSON.parse(JSON.stringify(state.settings));
    openModal(
      modalHead(tr('import.m098'), tr('import.m099')) +
      '<div class="modal-body">' + transcodeSettingsBlocks() + '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-primary" data-action="import-settings-save">' + tr('library.m146') + '</button></div>',
      true,
      { draft: true }
    );
    var modal = $('#veil-root .modal');
    if (modal) {
      modal._tmrOnDiscard = function () {
        if (!ui.importSettingsSnapshot) return;
        state.settings = ui.importSettingsSnapshot;
        ui.importSettingsSnapshot = null;
        save();
        if (routeName() === 'admin/import') renderImport();
      };
    }
  }

  async function saveImportSettings() {
    var ok = await persistSettingsNow();
    if (!ok) return;
    ui.importSettingsSnapshot = null;
    closeModal();
    toast(tr('import.m100'));
    if (routeName() === 'admin/import') renderImport();
  }

  async function pauseAllImports() {
    try {
      var res = await api('/api/admin/import/pause-all', { method: 'POST', body: {} });
      await refreshJobs();
      toast(tr('import.m101', { n: res.paused || 0 }));
      renderImport();
    } catch (e) { notifyError(e); }
  }

  async function resumeAllImports() {
    try {
      var res = await api('/api/admin/import/resume-all', { method: 'POST', body: {} });
      await refreshJobs();
      toast(tr('import.m102', { n: res.resumed || 0 }));
      renderImport();
    } catch (e) { notifyError(e); }
  }

  function openImportPause() {
    var ids = selectedJobIDs();
    if (!ids.length) return;
    var running = state.incoming.some(function (f) {
      return ui.importSelected[f.jobId] && (f.status === 'transcoding' || f.status === 'probing');
    });
    if (!running) { doImportPause(false); return; }
    openModal(
      modalHead(tr('import.m062'), tr('import.m063')) +
      '<div class="modal-body"><p class="hint">' + tr('import.m066') + '</p></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('import.m061') + '</button><button class="btn btn-primary" data-action="import-pause-wait">' + tr('import.m064') + '</button><button class="btn btn-danger" data-action="import-pause-now">' + tr('import.m065') + '</button></div>'
    );
  }

  async function doImportPause(interrupt) {
    var ids = selectedJobIDs();
    if (!ids.length) return;
    try {
      var res = await api('/api/admin/import/pause', { method: 'POST', body: { ids: ids, interrupt: !!interrupt } });
      ui.importSelected = {};
      ui.batchMode.jobs = false;
      ui.selAnchor.jobs = null;
      closeModal();
      await refreshJobs();
      toast(tr('import.m067', { n: res.paused || 0 }));
      render();
    } catch (e) { notifyError(e); }
  }

  async function importResume() {
    var ids = selectedJobIDs();
    if (!ids.length) return;
    try {
      var res = await api('/api/admin/import/resume', { method: 'POST', body: { ids: ids } });
      ui.importSelected = {};
      ui.batchMode.jobs = false;
      ui.selAnchor.jobs = null;
      await refreshJobs();
      toast(tr('import.m068', { n: res.resumed || 0 }));
      render();
    } catch (e) { notifyError(e); }
  }

  function openImportDelete() {
    var ids = selectedJobIDs();
    if (!ids.length) return;
    var ready = 0, unfinished = 0;
    state.incoming.forEach(function (f) {
      if (!ui.importSelected[f.jobId]) return;
      if (f.status === 'done') ready++; else unfinished++;
    });
    var detail = tr('import.m070');
    if (ready && !unfinished) detail = tr('import.m086');
    openModal(
      modalHead(tr('import.m069'), detail) +
      '<div class="modal-body"><p class="hint">' + tr('import.m073', { n: ids.length }) + '</p></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('import.m061') + '</button><button class="btn" data-action="import-delete-recycle">' + tr('import.m071') + '</button><button class="btn btn-danger" data-action="import-delete-discard">' + tr('import.m072') + '</button></div>'
    );
  }

  async function doImportDelete(mode) {
    var ids = selectedJobIDs();
    if (!ids.length) return;
    try {
      var res = await api('/api/admin/import/delete', { method: 'POST', body: { ids: ids, mode: mode } });
      ui.importSelected = {};
      ui.batchMode.jobs = false;
      ui.selAnchor.jobs = null;
      closeModal();
      await Promise.all([refreshJobs(), refreshIncomingFiles()]);
      toast(tr('import.m073', { n: res.deleted || 0 }));
      render();
    } catch (e) { notifyError(e); }
  }

  function clearFinishedJobs() {
    confirmBox(tr('import.m056'), tr('import.m074'), tr('import.m075'), true, function (ok) {
      if (!ok) return;
      api('/api/admin/import/clear-finished', { method: 'POST', body: {} }).then(function (res) {
        ui.importSelected = {};
        ui.batchMode.jobs = false;
        ui.selAnchor.jobs = null;
        return refreshJobs().then(function () {
          toast(tr('import.m076', { n: res.removed || 0 }));
          render();
        });
      }).catch(function (e) { notifyError(e); });
    });
  }

  async function importRetry(idx) {
    var f = state.incoming[idx];
    if (!f || !f.jobId) return;
    try {
      await api('/api/admin/import/' + f.jobId + '/retry', { method: 'POST', body: {} });
      await refreshJobs();
      toast(tr('import.m033'));
      render();
    } catch (e) { notifyError(e); }
  }

  function uploadStatusText(item) {
    if (item.status === 'done') return tr('import.m048');
    if (item.status === 'failed') return tr('import.m049');
    if (item.status === 'uploading') return tr('import.m047');
    return tr('import.m046');
  }

  function uploadProgressHTML(run) {
    var rows = run.items.map(function (item, idx) {
      return '<div class="upload-row" data-upload-row="' + idx + '">' +
        '<div class="upload-name"><b>' + esc(item.file.name) + '</b><span data-upload-state>' + uploadStatusText(item) + '</span></div>' +
        '<div class="upload-meter"><div class="bar"><i data-upload-bar style="width:0%"></i></div><b data-upload-pct>0%</b></div></div>';
    }).join('');
    return modalHead(tr('import.m043'), tr('import.m044', { n: run.items.length })) +
      '<div class="modal-body"><div class="upload-list">' + rows + '</div><p class="hint">' + tr('import.m104') + '</p></div>' +
      '<div class="modal-foot"><span class="dim" id="upload-summary">' + tr('import.m045') + '</span><span class="grow"></span><button class="btn" data-action="upload-toggle-pause">' + tr('import.m105') + '</button><button class="btn" data-action="modal-close">' + tr('modal.m001') + '</button></div>';
  }

  function updateUploadRow(run, idx) {
    if (ui.upload !== run) return;
    var item = run.items[idx];
    var row = document.querySelector('[data-upload-row="' + idx + '"]');
    if (!item || !row) return;
    var pct = Math.max(0, Math.min(100, Math.round(Number(item.progress) || 0)));
    var bar = row.querySelector('[data-upload-bar]');
    var label = row.querySelector('[data-upload-pct]');
    var stateText = row.querySelector('[data-upload-state]');
    if (bar) bar.style.width = pct + '%';
    if (label) label.textContent = pct + '%';
    if (stateText) stateText.textContent = uploadStatusText(item) + (item.error ? (isEnglish() ? ': ' : '：') + localizeServerText(item.error) : '');
  }

  function setUploadSummary(text) {
    var el = $('#upload-summary');
    if (el) el.textContent = text;
  }

  var CHUNK_SIZE = 4 * 1024 * 1024;
  var CHUNK_THRESHOLD = 8 * 1024 * 1024;
  var UPLOAD_SESSION_KEY = 'tmr.upload.sessions';

  var SHA256_K = new Uint32Array([
    0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
    0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
    0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
    0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
    0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
    0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
    0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
    0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2
  ]);

  function sha256Rotate(x, n) { return (x >>> n) | (x << (32 - n)); }

  function sha256New() {
    return {
      h: new Uint32Array([0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19]),
      buf: new Uint8Array(64),
      len: 0,
      bytes: 0
    };
  }

  function sha256Block(ctx, data, offset) {
    var w = new Uint32Array(64);
    var i;
    for (i = 0; i < 16; i++) {
      var p = offset + i * 4;
      w[i] = ((data[p] << 24) | (data[p + 1] << 16) | (data[p + 2] << 8) | data[p + 3]) >>> 0;
    }
    for (i = 16; i < 64; i++) {
      var x = w[i - 15];
      var y = w[i - 2];
      var s0 = (sha256Rotate(x, 7) ^ sha256Rotate(x, 18) ^ (x >>> 3)) >>> 0;
      var s1 = (sha256Rotate(y, 17) ^ sha256Rotate(y, 19) ^ (y >>> 10)) >>> 0;
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
    }
    var a = ctx.h[0], b = ctx.h[1], c = ctx.h[2], d = ctx.h[3];
    var e = ctx.h[4], f = ctx.h[5], g = ctx.h[6], hh = ctx.h[7];
    for (i = 0; i < 64; i++) {
      var s1e = (sha256Rotate(e, 6) ^ sha256Rotate(e, 11) ^ sha256Rotate(e, 25)) >>> 0;
      var ch = ((e & f) ^ (~e & g)) >>> 0;
      var t1 = (hh + s1e + ch + SHA256_K[i] + w[i]) >>> 0;
      var s0a = (sha256Rotate(a, 2) ^ sha256Rotate(a, 13) ^ sha256Rotate(a, 22)) >>> 0;
      var maj = ((a & b) ^ (a & c) ^ (b & c)) >>> 0;
      var t2 = (s0a + maj) >>> 0;
      hh = g;
      g = f;
      f = e;
      e = (d + t1) >>> 0;
      d = c;
      c = b;
      b = a;
      a = (t1 + t2) >>> 0;
    }
    ctx.h[0] = (ctx.h[0] + a) >>> 0;
    ctx.h[1] = (ctx.h[1] + b) >>> 0;
    ctx.h[2] = (ctx.h[2] + c) >>> 0;
    ctx.h[3] = (ctx.h[3] + d) >>> 0;
    ctx.h[4] = (ctx.h[4] + e) >>> 0;
    ctx.h[5] = (ctx.h[5] + f) >>> 0;
    ctx.h[6] = (ctx.h[6] + g) >>> 0;
    ctx.h[7] = (ctx.h[7] + hh) >>> 0;
  }

  function sha256Update(ctx, data) {
    ctx.bytes += data.length;
    var offset = 0;
    if (ctx.len) {
      var take = Math.min(64 - ctx.len, data.length);
      ctx.buf.set(data.subarray(0, take), ctx.len);
      ctx.len += take;
      offset += take;
      if (ctx.len === 64) {
        sha256Block(ctx, ctx.buf, 0);
        ctx.len = 0;
      }
    }
    while (offset + 64 <= data.length) {
      sha256Block(ctx, data, offset);
      offset += 64;
    }
    if (offset < data.length) {
      ctx.buf.set(data.subarray(offset), 0);
      ctx.len = data.length - offset;
    }
  }

  function sha256Final(ctx) {
    var bitHi = Math.floor(ctx.bytes / 0x20000000);
    var bitLo = (ctx.bytes << 3) >>> 0;
    var pad = new Uint8Array(ctx.len < 56 ? 64 : 128);
    pad.set(ctx.buf.subarray(0, ctx.len));
    pad[ctx.len] = 0x80;
    var end = pad.length;
    pad[end - 8] = (bitHi >>> 24) & 255;
    pad[end - 7] = (bitHi >>> 16) & 255;
    pad[end - 6] = (bitHi >>> 8) & 255;
    pad[end - 5] = bitHi & 255;
    pad[end - 4] = (bitLo >>> 24) & 255;
    pad[end - 3] = (bitLo >>> 16) & 255;
    pad[end - 2] = (bitLo >>> 8) & 255;
    pad[end - 1] = bitLo & 255;
    sha256Block(ctx, pad, 0);
    if (pad.length === 128) sha256Block(ctx, pad, 64);
    var out = '';
    for (var i = 0; i < 8; i++) out += ('00000000' + ctx.h[i].toString(16)).slice(-8);
    return out;
  }

  async function fileSHA256(file, run) {
    var ctx = sha256New();
    var step = 1048576;
    for (var offset = 0; offset < file.size; offset += step) {
      if (run && run.cancelled) {
        var abortErr = new Error(tr('import.m047'));
        abortErr.aborted = true;
        throw abortErr;
      }
      var chunk = await file.slice(offset, Math.min(offset + step, file.size)).arrayBuffer();
      sha256Update(ctx, new Uint8Array(chunk));
      await new Promise(function (resolve) { setTimeout(resolve, 0); });
    }
    return sha256Final(ctx);
  }

  function uploadFingerprint(file, sha) {
    return file.name + ':' + file.size + ':' + (Number(file.lastModified) || 0) + ':' + sha;
  }

  function readUploadSessions() {
    try {
      var all = JSON.parse(localStorage.getItem(UPLOAD_SESSION_KEY) || '{}') || {};
      var now = Date.now();
      var kept = [];
      Object.keys(all).forEach(function (key) {
        var item = all[key];
        if (item && item.id && Number(item.expiresAt) > now) kept.push([key, item]);
      });
      kept.sort(function (a, b) { return Number(b[1].expiresAt) - Number(a[1].expiresAt); });
      if (kept.length > 100) kept = kept.slice(0, 100);
      var out = {};
      kept.forEach(function (pair) { out[pair[0]] = pair[1]; });
      localStorage.setItem(UPLOAD_SESSION_KEY, JSON.stringify(out));
      return out;
    } catch (e) { return {}; }
  }

  function storeUploadSession(fingerprint, session) {
    var all = readUploadSessions();
    all[fingerprint] = { id: session.id, sizeBytes: session.sizeBytes, expiresAt: session.expiresAt };
    try { localStorage.setItem(UPLOAD_SESSION_KEY, JSON.stringify(all)); } catch (e) { /* 配额不足时忽略 */ }
  }

  function dropUploadSession(fingerprint) {
    var all = readUploadSessions();
    delete all[fingerprint];
    try { localStorage.setItem(UPLOAD_SESSION_KEY, JSON.stringify(all)); } catch (e) { /* 忽略 */ }
  }

  function sleep(ms) {
    return new Promise(function (resolve) { setTimeout(resolve, ms); });
  }

  function uploadOne(file, item, run) {
    if (file.size >= CHUNK_THRESHOLD) return uploadChunked(file, item, run);
    return uploadSingle(file, item, run);
  }

  function uploadSingle(file, item, run) {
    return new Promise(function (resolve, reject) {
      var xhr = new XMLHttpRequest();
      run.xhr = xhr;
      xhr.open('POST', '/api/admin/upload');
      xhr.setRequestHeader('X-TMR-CSRF', '1');
      xhr.upload.onprogress = function (e) {
        if (!e.lengthComputable || !e.total) return;
        item.progress = e.loaded / e.total * 100;
        updateUploadRow(run, item.index);
      };
      xhr.onload = function () {
        if (run.xhr === xhr) run.xhr = null;
        var data = null;
        try { data = JSON.parse(xhr.responseText || ''); } catch (e) { /* 空响应 */ }
        if (xhr.status >= 200 && xhr.status < 300) {
          item.progress = 100;
          resolve(data);
          return;
        }
        var err = new Error(apiErrorMessage(data, tr('import.m052')));
        err.status = xhr.status;
        err.code = data && data.error ? data.error.code : '';
        reject(err);
      };
      xhr.onerror = function () {
        if (run.xhr === xhr) run.xhr = null;
        reject(new Error(tr('import.m052')));
      };
      xhr.onabort = function () {
        if (run.xhr === xhr) run.xhr = null;
        var err = new Error(tr('import.m047'));
        err.aborted = true;
        reject(err);
      };
      var form = new FormData();
      form.append('file', file, file.name);
      xhr.send(form);
    });
  }

  function uploadChunkRequest(session, index, blob, item, run, basePct) {
    return new Promise(function (resolve, reject) {
      var xhr = new XMLHttpRequest();
      run.xhr = xhr;
      xhr.open('PUT', '/api/admin/upload/session/' + encodeURIComponent(session.id) + '/chunk?index=' + index);
      xhr.setRequestHeader('X-TMR-CSRF', '1');
      xhr.setRequestHeader('Content-Type', 'application/octet-stream');
      xhr.upload.onprogress = function (e) {
        if (!e.lengthComputable || !e.total) return;
        item.progress = basePct + (e.loaded / e.total) * (100 / session.totalChunks);
        updateUploadRow(run, item.index);
      };
      xhr.onload = function () {
        if (run.xhr === xhr) run.xhr = null;
        var data = null;
        try { data = JSON.parse(xhr.responseText || ''); } catch (e) { /* 空响应 */ }
        if (xhr.status >= 200 && xhr.status < 300) { resolve(data); return; }
        var err = new Error(apiErrorMessage(data, tr('import.m052')));
        err.status = xhr.status;
        err.code = data && data.error ? data.error.code : '';
        reject(err);
      };
      xhr.onerror = function () {
        if (run.xhr === xhr) run.xhr = null;
        reject(new Error(tr('import.m052')));
      };
      xhr.onabort = function () {
        if (run.xhr === xhr) run.xhr = null;
        var err = new Error(tr('import.m047'));
        err.aborted = true;
        reject(err);
      };
      xhr.send(blob);
    });
  }

  async function uploadChunked(file, item, run) {
    var sha = await fileSHA256(file, run);
    if (run.cancelled || ui.upload !== run) {
      var stopErr = new Error(tr('import.m047'));
      stopErr.aborted = true;
      throw stopErr;
    }
    var fingerprint = uploadFingerprint(file, sha);
    var session = null;
    var saved = readUploadSessions()[fingerprint];
    if (saved && saved.id) {
      try {
        session = await api('/api/admin/upload/session/' + encodeURIComponent(saved.id));
      } catch (e) {
        if (e.status === 404 || e.status === 409 || e.status === 410 || e.status === 400) dropUploadSession(fingerprint);
        else throw e;
      }
    }
    if (!session || Number(session.sizeBytes) !== file.size) {
      session = await api('/api/admin/upload/session', {
        method: 'POST',
        body: { fileName: file.name, sizeBytes: file.size, chunkSize: CHUNK_SIZE, fingerprint: fingerprint, sha256: sha }
      });
      storeUploadSession(fingerprint, session);
    }
    run.sessions[session.id] = true;
    run.fingerprints[fingerprint] = true;
    var received = {};
    (session.received || []).forEach(function (index) { received[index] = true; });
    var total = Number(session.totalChunks) || 0;
    if (!total) throw new Error(tr('import.m052'));
    for (var index = 0; index < total; index++) {
      while (run.paused && ui.upload === run) await sleep(200);
      if (ui.upload !== run) throw new Error(tr('import.m047'));
      if (received[index]) { item.progress = (index + 1) / total * 100; continue; }
      var start = index * Number(session.chunkSize);
      var end = Math.min(start + Number(session.chunkSize), file.size);
      var blob = file.slice(start, end);
      var basePct = index / total * 100;
      var lastError = null;
      var done = false;
      for (var attempt = 0; attempt < 3; attempt++) {
        try {
          await uploadChunkRequest(session, index, blob, item, run, basePct);
          done = true;
          break;
        } catch (e) {
          lastError = e;
          if (e.status === 401 || e.status === 404 || e.status === 410) throw e;
          if (attempt < 2) await sleep(1000 * Math.pow(2, attempt));
        }
      }
      if (!done) throw lastError || new Error(tr('import.m052'));
      received[index] = true;
      item.progress = (index + 1) / total * 100;
      updateUploadRow(run, item.index);
    }
    var result = await api('/api/admin/upload/session/' + encodeURIComponent(session.id) + '/complete', { method: 'POST', body: {} });
    dropUploadSession(fingerprint);
    delete run.sessions[session.id];
    delete run.fingerprints[fingerprint];
    item.progress = 100;
    return result;
  }

  function cancelUpload(run) {
    if (!run || run.finished) return;
    run.finished = true;
    run.cancelled = true;
    if (run.xhr) {
      try { run.xhr.abort(); } catch (e) { /* 忽略 */ }
      run.xhr = null;
    }
    Object.keys(run.sessions || {}).forEach(function (id) {
      api('/api/admin/upload/session/' + encodeURIComponent(id), { method: 'DELETE' }).catch(function () {});
    });
    Object.keys(run.fingerprints || {}).forEach(function (fingerprint) { dropUploadSession(fingerprint); });
    if (ui.upload === run) ui.upload = null;
    closeModal();
    toast(tr('import.m254'));
  }

  async function startUpload(files, targetDir) {
    var run = {
      items: files.map(function (file, idx) {
        return { file: file, index: idx, progress: 0, status: 'waiting', error: '' };
      }),
      done: 0,
      failed: 0,
      paused: false,
      finished: false,
      cancelled: false,
      sessions: {},
      fingerprints: {},
      xhr: null
    };
    var unauthorized = false;
    var uploaded = [];
    ui.upload = run;
    openModal(uploadProgressHTML(run), true);
    var uploadModal = $('#veil-root .modal');
    if (uploadModal) uploadModal._tmrUpload = run;
    for (var i = 0; i < run.items.length; i++) {
      while (run.paused && ui.upload === run) await sleep(200);
      if (ui.upload !== run) break;
      var item = run.items[i];
      item.status = 'uploading';
      updateUploadRow(run, i);
      setUploadSummary(tr('import.m050', { n: i + 1, total: run.items.length }));
      try {
        var uploadedRes = await uploadOne(item.file, item, run);
        if (uploadedRes && uploadedRes.uploaded) uploaded = uploaded.concat(uploadedRes.uploaded);
        item.status = 'done';
        run.done += 1;
      } catch (e) {
        item.status = 'failed';
        item.error = e.message || tr('import.m052');
        run.failed += 1;
        updateUploadRow(run, i);
        if (e.status === 401) {
          unauthorized = true;
          navigate('/admin/login');
          break;
        }
        continue;
      }
      updateUploadRow(run, i);
    }
    run.finished = true;
    if (run.cancelled) return;
    if (unauthorized) { ui.upload = null; return; }
    var summary = tr('import.m051', { done: run.done, failed: run.failed });
    setUploadSummary(summary);
    toast(summary);
    try {
      if (targetDir && uploaded.length) {
        var scan = await api('/api/admin/import/scan', { method: 'POST', body: { dirId: Number(targetDir), files: uploaded } });
        closeModal();
        toast(tr('library.m188', { n: scan.created || 0 }));
        await Promise.all([refreshJobs(), refreshIncomingFiles()]);
        if (routeName() === 'admin/library') renderLibrary();
        return;
      }
      await Promise.all([refreshIncomingFiles(), refreshJobs()]);
      if (run.done && routeName() === 'admin/import') ui.importTab = 'incoming';
      if (routeName() === 'admin/import') renderImport();
    } catch (e) { notifyError(e); }
  }

  function importUpload() {
    var input = document.createElement('input');
    input.type = 'file';
    input.accept = 'audio/*';
    input.multiple = true;
    input.addEventListener('change', function () {
      var files = Array.prototype.slice.call(input.files || []);
      if (!files.length) return;
      var total = files.reduce(function (sum, file) { return sum + file.size; }, 0);
      if (files.length > UPLOAD_WARN_FILES || total > UPLOAD_WARN_BYTES) {
        var size = total >= 1048576 ? (total / 1048576).toFixed(1) + ' MiB' : Math.max(1, Math.round(total / 1024)) + ' KiB';
        confirmBox(tr('import.m040'), tr('import.m041', { n: files.length, size: size }), tr('import.m042'), true, function (ok) {
          if (ok) startUpload(files);
        });
        return;
      }
      startUpload(files);
    });
    input.click();
  }

  /* ---------- 账号与监听 ---------- */

  function sortedListeners() {
    return (state.adminListeners || []).slice().sort(function (a, b) {
      return (Number(a.joinedAt) || 0) - (Number(b.joinedAt) || 0);
    });
  }

  function listenerRow(l, index) {
    return '<div class="listener"><span class="rank">' + (index + 1) + '</span><span class="who"><b>' + esc(l.device) + '</b><span>' + esc(l.ip) + ' / ' + esc(l.mode) + ' / ' + tr('settings.m183') + ' ' + fmtClock(l.joinedAt) + '</span></span><button class="btn btn-sm btn-ghost" data-action="listener-kick" data-id="' + esc(l.id || '') + '">' + tr('settings.m143') + '</button></div>';
  }

  function accountSection() {
    var listeners = sortedListeners();
    var visible = listeners.slice(0, 5);
    return '<div class="card settings-section">' +
      '<div class="set-block"><h3>' + icon('user') + tr('settings.m136') + '</h3>' +
      '<div class="set-inline"><div class="field"><label for="s-user">' + tr('settings.m137') + '</label><input class="input" id="s-user" value="' + esc(state.admin.username) + '"></div><div class="field"><label for="s-curpass">' + tr('settings.m192') + '</label><input class="input" id="s-curpass" type="password" autocomplete="current-password"></div><div class="field"><label for="s-pass">' + tr('settings.m138') + '</label><input class="input" id="s-pass" type="password" autocomplete="new-password" placeholder="' + tr('settings.m139') + '"></div></div>' +
      '<div class="set-actions"><button class="btn btn-sm" data-action="admin-save">' + tr('settings.m140') + '</button><button class="btn btn-sm btn-danger" data-action="logout">' + tr('settings.m141') + '</button></div>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m177') + '</b><span>' + tr('settings.m179') + '</span></div><label class="switch"><input type="checkbox" data-setting="showAdmin"' + (state.settings.showAdmin ? ' checked' : '') + '><span class="track"></span></label></div>' +
      '</div>' +
      '<div class="set-block"><h3>' + icon('globe') + tr('settings.m263') + '</h3>' +
      '<div class="field"><label for="s-timezone">' + tr('settings.m264') + '</label><select class="select" id="s-timezone" style="max-width:300px" data-setting="timezone">' + timeZoneOptions(state.settings.timezone || 'UTC') + '</select><span class="hint">' + tr('settings.m265') + '</span></div>' +
      '</div>' +
      '<div class="set-block"><h3>' + icon('user') + tr('settings.m142') + ' <span class="badge badge-ok">' + state.listenersCount + '</span></h3>' +
      visible.map(listenerRow).join('') +
      (state.listenersCount > 5 ? '<button class="btn btn-sm listener-more" data-action="listeners-more">' + tr('settings.m180') + '</button>' : '') +
      '<p class="desc">' + tr('settings.m182') + '</p>' +
      '<p class="desc">' + tr('settings.m144') + ' SQLite' + commaSep() + tr('settings.m145') + '</p>' +
      '</div>' +
      '<div class="set-block"><h3>' + icon('refresh') + tr('settings.m188') + '</h3>' +
      '<div class="set-field"><div class="info"><b>' + tr('settings.m189') + '</b><span>' + tr('settings.m190') + '</span></div><button class="btn btn-sm btn-danger" data-action="factory-reset-open">' + tr('settings.m188') + '</button></div>' +
      '</div></div>';
  }

  async function saveAdminAccount() {
    var username = (($('#s-user') || {}).value || '').trim();
    var current = (($('#s-curpass') || {}).value || '');
    var next = (($('#s-pass') || {}).value || '');
    if (!current) { toast(tr('settings.m193')); return; }
    try {
      await api('/api/admin/account', { method: 'POST', body: { currentPassword: current, username: username, password: next } });
      state.admin.username = username;
      toast(tr('events.m032'));
      render();
    } catch (e) { notifyError(e); }
  }

  async function kickListener(id) {
    if (!id) return;
    try {
      await api('/api/admin/listeners/' + id + '/disconnect', { method: 'POST', body: {} });
      await refreshListeners();
      render();
      toast(tr('events.m023'));
    } catch (e) { notifyError(e); }
  }

  /* ---------- 存储与素材 ---------- */

  async function saveStorage() {
    if (ui.storageSetup) { saveSetupStorage(); return; }
    var isNew = !ui.storageEditId;
    var id = (($('#st-id') || {}).value || '').trim();
    var name = (($('#st-name') || {}).value || '').trim().slice(0, 40);
    var type = ($('#st-type') || {}).value || 's3';
    var err = $('#storage-error');
    if (isNew) {
      if (!/^[a-z][a-z0-9_]*$/.test(id) || id.length > 24) {
        if (err) err.textContent = 'id ' + tr('settings.m128');
        return;
      }
      if (storageByIdIn(state.settings.storages, id)) {
        if (err) err.textContent = 'id ' + tr('settings.m129');
        return;
      }
    } else {
      id = ui.storageEditId;
    }
    var form = readStorageForm(isNew ? storageDefaults(id, name, type, false) : storageById(id));
    var payload = {
      name: form.name, type: form.type, endpoint: form.endpoint, bucket: form.bucket,
      region: form.region, accessKey: form.accessKey, secretKey: form.secretKey,
      url: form.url, username: form.username, password: form.password
    };
    if (isNew) {
      payload.id = id;
    } else {
      payload.clearSecret = !!(document.getElementById('st-clear-secret') || {}).checked;
      payload.clearPassword = !!(document.getElementById('st-clear-pass') || {}).checked;
    }
    try {
      var res = isNew
        ? await api('/api/admin/storages', { method: 'POST', body: payload })
        : await api('/api/admin/storages/' + encodeURIComponent(id), { method: 'PATCH', body: payload });
      await refreshSettingsOnly();
      closeModal();
      render();
      var warnings = (res && res.warnings) || [];
      toast(warnings.length ? warnings.join(' ') : (isNew ? tr('settings.m130') : tr('settings.m131')));
    } catch (e) {
      if (err) err.textContent = e.detail ? e.message + '\n' + e.detail : e.message;
    }
  }

  async function deleteStorage(id) {
    var s = storageById(id);
    if (!s || s.builtin || s.type === 'local') return;
    var res;
    try {
      res = await api('/api/admin/storages/' + encodeURIComponent(id) + '/sources', { timeoutMs: 15000 });
    } catch (e) { notifyError(e); return; }
    var items = res.items || [];
    if (!items.length) {
      confirmBox(tr('settings.m132'), tr('settings.m133'), tr('settings.m134'), true, function (ok) {
        if (!ok) return;
        deleteStorageDirect(id, '');
      });
      return;
    }
    var targets = state.settings.storages.filter(function (item) { return item.id !== id; });
    var options = targets.map(function (item) {
      return '<option value="' + esc(item.id) + '">' + esc(storageLabel(item)) + ' (' + esc(item.id) + ')</option>';
    }).join('');
    openModal(
      modalHead(tr('settings.m132'), storageLabel(s)) +
      '<div class="modal-body">' +
      '<p class="hint">' + tr('storage.m057', { n: items.length }) + '</p>' +
      (targets.length ? '<div class="field"><label for="st-del-target">' + tr('storage.m060') + '</label><select class="select" id="st-del-target">' + options + '</select></div>' : '') +
      '</div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button>' +
      (targets.length ? '<button class="btn btn-primary" data-action="storage-delete-migrate" data-id="' + esc(id) + '">' + tr('storage.m058') + '</button>' : '') +
      '<button class="btn btn-danger" data-action="storage-delete-purge" data-id="' + esc(id) + '">' + tr('storage.m059') + '</button></div>',
      false,
      { draft: true }
    );
  }

  async function migrateStorageThenDelete(id) {
    var select = document.getElementById('st-del-target');
    if (!select || !select.value) return;
    try {
      var res = await api('/api/admin/storages/' + encodeURIComponent(id) + '?mode=migrate&target=' + encodeURIComponent(select.value), { method: 'DELETE', timeoutMs: 40000 });
      closeModal();
      toast(res.retiring ? tr('storage.m061') : tr('settings.m135'));
      await Promise.all([refreshSettingsOnly(), refreshTransfers(), refreshTracks()]);
      render();
    } catch (e) { notifyError(e); }
  }

  function purgeStorageThenDelete(id) {
    confirmBox(tr('settings.m132'), tr('storage.m062'), tr('storage.m059'), true, function (ok) {
      if (!ok) return;
      (async function () {
        try {
          var res = await api('/api/admin/storages/' + encodeURIComponent(id) + '?mode=purge', { method: 'DELETE', timeoutMs: 60000 });
          closeModal();
          toast(tr('storage.m063'));
          await Promise.all([refreshSettingsOnly(), refreshTracks()]);
          render();
        } catch (e) { notifyError(e); }
      })();
    });
  }

  function deleteStorageDirect(id, query) {
    api('/api/admin/storages/' + encodeURIComponent(id) + (query || ''), { method: 'DELETE' }).then(function () {
      return refreshSettingsOnly().then(function () {
        render();
        toast(tr('settings.m135'));
      });
    }).catch(function (e) { notifyError(e); });
  }

  async function refreshCleanup() {
    var res = await api('/api/admin/storage-cleanup', { timeoutMs: 12000 });
    adminState.cleanup = res.items || [];
    var ids = {};
    adminState.cleanup.forEach(function (item) { ids[String(item.id)] = true; });
    Object.keys(ui.cleanupSelected).forEach(function (id) { if (!ids[id]) delete ui.cleanupSelected[id]; });
  }

  function goStorageTab(tab) {
    if (tab !== 'files') {
      ui.origSelected = {};
      ui.batchMode.orig = false;
      ui.selAnchor.orig = null;
    }
    if (tab !== 'transfers') {
      ui.transferSelected = {};
      ui.batchMode.transfer = false;
      ui.selAnchor.transfer = null;
    }
    if (tab !== 'cleanup') {
      ui.cleanupSelected = {};
      ui.batchMode.cleanup = false;
      ui.selAnchor.cleanup = null;
    }
    ui.storageTab = tab;
    ui.storageTabAnim = true;
    if (routeName() !== 'admin/storage') {
      navigate('/admin/storage');
      return;
    }
    if (tab === 'cleanup') {
      refreshCleanup().then(function () { renderStoragePage(); }).catch(function (e) { notifyError(e); });
    } else {
      renderStoragePage();
    }
  }

  function maybeOpenRemoteCleanup() {
    goStorageTab('cleanup');
  }

  async function retryRemoteCleanup(id, button) {
    if (button && button.disabled) return;
    var old = button ? button.textContent : '';
    if (button) {
      button.disabled = true;
      button.textContent = tr('settings.m203');
    }
    try {
      await api('/api/admin/storage-cleanup/' + id + '/retry', { method: 'POST', body: {}, timeoutMs: 20000 });
      toast(tr('settings.m211'));
      await refreshCleanup();
      renderStoragePage();
    } catch (e) {
      showErrorDetail(e);
      if (button) {
        button.disabled = false;
        button.textContent = old;
      }
    }
  }

  function cleanupSelectedIds() {
    return Object.keys(ui.cleanupSelected).map(function (id) { return Number(id); });
  }

  async function retryCleanupBulk(ids) {
    try {
      var res = await api('/api/admin/storage-cleanup/retry', { method: 'POST', body: { ids: ids || [] }, timeoutMs: 60000 });
      toast(tr('storage.m095', { done: res.done || 0, failed: res.failed || 0 }));
      await refreshCleanup();
      renderStoragePage();
    } catch (e) { showErrorDetail(e); }
  }

  function removeCleanupBulk(ids) {
    if (!ids.length) return;
    confirmBox(tr('storage.m091'), tr('storage.m088'), tr('storage.m091'), true, function (ok) {
      if (!ok) return;
      api('/api/admin/storage-cleanup/remove', { method: 'POST', body: { ids: ids }, timeoutMs: 20000 }).then(async function (res) {
        toast(tr('storage.m096', { n: res.removed || 0 }));
        await refreshCleanup();
        if (!cleanupItems().length) {
          ui.batchMode.cleanup = false;
          ui.cleanupSelected = {};
          ui.selAnchor.cleanup = null;
        }
        renderStoragePage();
      }).catch(function (e) { showErrorDetail(e); });
    });
  }

  function forceRemoteCleanup(id) {
    removeCleanupBulk([id]);
  }

  async function testStorage(id) {
    var button = document.querySelector('[data-action="storage-test"][data-id="' + id + '"]');
    if (button && button.disabled) return;
    var old = button ? button.textContent : '';
    if (button) {
      button.disabled = true;
      button.textContent = tr('settings.m203');
    }
    try {
      await api('/api/admin/storages/' + id + '/test', { method: 'POST', body: {}, timeoutMs: 12000 });
      toast(tr('events.m004'));
    } catch (e) {
      showErrorDetail(e);
    } finally {
      if (button) {
        button.disabled = false;
        button.textContent = old;
      }
    }
  }

  async function testStorageDraft() {
    var id = (($('#st-id') || {}).value || '').trim();
    var base = ui.storageEditId ? storageById(ui.storageEditId) : storageDefaults(id, '', 's3', false);
    var storage = readStorageForm(base);
    storage.id = id || storage.id;
    var button = document.querySelector('[data-action="storage-test-draft"]');
    var err = $('#storage-error');
    if (button && button.disabled) return;
    var old = button ? button.textContent : '';
    if (button) {
      button.disabled = true;
      button.textContent = tr('settings.m203');
    }
    if (err) {
      err.style.color = 'var(--dim)';
      err.textContent = tr('settings.m203');
    }
    try {
      await api('/api/admin/storages/test-draft', { method: 'POST', body: { storage: storage }, timeoutMs: 12000 });
      if (err) {
        err.style.color = 'var(--ok)';
        err.textContent = tr('auth.m079');
      }
    } catch (e) {
      if (err) {
        err.style.color = 'var(--danger)';
        err.textContent = e.detail ? e.message + '\n' + e.detail : e.message;
      }
    } finally {
      if (button) {
        button.disabled = false;
        button.textContent = old;
      }
    }
  }

  function storageName(id) {
    var found = storageByIdIn(state.settings.storages, id);
    return found ? storageLabel(found) : (id || tr('storage.m017'));
  }

  function storageTransferText(summary) {
    return tr('settings.m223', {
      pending: summary.pending || 0,
      running: summary.running || 0,
      failed: summary.failed || 0,
      done: summary.done || 0
    });
  }

  function transferKindLabel(kind) {
    return (kind === 'migrate' || kind === 'move') ? tr('storage.m015') : tr('storage.m016');
  }

  function transferStateLabel(state) {
    if (state === 'running') return tr('storage.m019');
    if (state === 'failed') return tr('storage.m020');
    if (state === 'done') return tr('storage.m103');
    return tr('storage.m018');
  }

  function transferStateClass(state) {
    if (state === 'failed') return 'badge-danger';
    if (state === 'running') return 'badge-warn';
    if (state === 'done') return 'badge-ok';
    return 'badge-dim';
  }

  function skipReasonLabel(code) {
    var labels = {
      no_local_original: tr('storage.m021'),
      already_on_target: tr('storage.m022'),
      not_on_source: tr('storage.m023'),
      already_queued: tr('storage.m024'),
      no_original: tr('storage.m077'),
      queue_error: tr('storage.m025')
    };
    return labels[code] || code;
  }

  function transferRowHTML(it) {
    var source = (it.kind === 'migrate' || it.kind === 'move') ? storageName(it.sourceStorage) : tr('storage.m017');
    var target = storageName(it.targetStorage);
    var pct = it.sizeBytes ? Math.min(100, Math.round((it.transferredBytes || 0) * 100 / it.sizeBytes)) : 0;
    var progress = it.sizeBytes && it.state !== 'failed' ? ' / ' + pct + '%' : '';
    var checked = !!ui.transferSelected[String(it.id)];
    return '<div class="ref-item transfer-row' + (checked ? ' selected' : '') + '" data-sel-key="transfer" data-sel-id="' + it.id + '" role="option" aria-selected="' + (checked ? 'true' : 'false') + '">' +
      '<label class="sel-box"><input type="checkbox" data-sel-check="transfer" data-sel-id="' + it.id + '"' + (checked ? ' checked' : '') + ' aria-label="' + tr('select.m001') + '"></label><div class="grow">' +
      '<b>' + esc(it.title || it.trackId) + '</b>' +
      '<span class="transfer-dir">' + esc(source) + ' → ' + esc(target) + '</span>' +
      '<span>' + transferKindLabel(it.kind) + ' / <span class="badge ' + transferStateClass(it.state) + '">' + transferStateLabel(it.state) + '</span>' + progress + '</span>' +
      (it.lastError ? '<span class="transfer-error">' + esc(localizeServerText(it.lastError)) + '</span>' : '') +
      '</div></div>';
  }

  function transferRowsHTML(items) {
    if (!items.length) return '<p class="hint">' + tr('settings.m231') + '</p>';
    return items.map(transferRowHTML).join('');
  }

  function applyTransfers() {
    var summary = state.transfersSummary || {};
    var before = selCount('transfer');
    var ids = {};
    (state.transfers || []).forEach(function (it) { ids[String(it.id)] = true; });
    Object.keys(ui.transferSelected).forEach(function (id) { if (!ids[id]) delete ui.transferSelected[id]; });
    var summaryEl = document.getElementById('transfer-summary');
    if (summaryEl) summaryEl.textContent = storageTransferText(summary);
    var pausedEl = document.getElementById('transfer-paused');
    if (pausedEl) pausedEl.style.display = state.transfersPaused ? '' : 'none';
    var actionsEl = document.getElementById('transfer-actions');
    if (actionsEl) actionsEl.innerHTML = transferActionButtonsHTML(summary, state.transfersPaused);
    var listEl = document.getElementById('transfer-list');
    if (listEl) listEl.innerHTML = transferRowsHTML(pageData('transfers', state.transfers || []).items);
    var pagerEl = document.getElementById('transfer-pager');
    if (pagerEl) pagerEl.innerHTML = pagerHTML('transfers', (state.transfers || []).length);
    if (ui.batchMode.transfer && before !== selCount('transfer')) syncBatchbar('transfer');
    if (ui.batchMode.transfer) syncSelectAllState('transfer');
  }

  async function toggleTransferPause() {
    try {
      await api('/api/admin/transfers/' + (state.transfersPaused ? 'resume' : 'pause'), { method: 'POST', body: {}, timeoutMs: 20000 });
      await refreshTransfers();
    } catch (e) { notifyError(e); }
  }

  function openRemoveTransfers() {
    var ids = Object.keys(ui.transferSelected).filter(function (id) { return ui.transferSelected[id]; });
    if (!ids.length) { toast(tr('storage.m050')); return; }
    ui.transferRemoveIds = ids;
    openModal(
      modalHead(tr('storage.m046'), tr('storage.m049', { n: ids.length })) +
      '<div class="modal-body"><p class="hint">' + tr('storage.m049', { n: ids.length }) + '</p></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-danger" data-action="transfer-remove-confirm">' + tr('storage.m046') + '</button></div>'
    );
  }

  async function removeSelectedTransfers() {
    var ids = ui.transferRemoveIds || [];
    if (!ids.length) return;
    try {
      var res = await api('/api/admin/transfers/remove', { method: 'POST', body: { ids: ids.map(Number) }, timeoutMs: 40000 });
      ui.transferRemoveIds = null;
      ui.transferSelected = {};
      ui.batchMode.transfer = false;
      ui.selAnchor.transfer = null;
      syncBatchbar('transfer');
      closeModal();
      toast(tr('storage.m047', { n: res.removed || 0 }));
      await Promise.all([refreshTransfers(), refreshTracks()]);
    } catch (e) { notifyError(e); }
  }

  function remoteStorages() {
    return state.settings.storages.filter(function (s) {
      return !s.builtin && s.type !== 'local';
    });
  }

  function originalsSelectedIds() {
    return Object.keys(ui.origSelected).filter(function (id) { return ui.origSelected[id]; });
  }

  function openOriginalsMove(ids) {
    if (!ids || !ids.length) ids = originalsSelectedIds();
    if (!ids.length) { toast(tr('storage.m078')); return; }
    ui.origMoveIds = ids;
    var options = state.settings.storages.map(function (s) {
      return '<option value="' + esc(s.id) + '">' + esc(storageLabel(s)) + ' (' + esc(s.id) + ')</option>';
    }).join('');
    openModal(
      modalHead(tr('storage.m080'), tr('storage.m079', { n: ids.length })) +
      '<div class="modal-body"><div class="field"><label for="orig-move-target">' + tr('storage.m081') + '</label><select class="select" id="orig-move-target">' + options + '</select>' +
      '<span class="hint">' + tr('storage.m098') + '</span></div></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-primary" data-action="orig-move-confirm">' + tr('storage.m075') + '</button></div>',
      false,
      { draft: true }
    );
  }

  async function confirmOriginalsMove() {
    var ids = ui.origMoveIds || [];
    var target = $('#orig-move-target');
    if (!ids.length || !target || !target.value) return;
    try {
      var res = await api('/api/admin/originals/move', { method: 'POST', body: { trackIds: ids, targetStorage: target.value }, timeoutMs: 30000 });
      ui.origMoveIds = null;
      ui.origSelected = {};
      ui.batchMode.orig = false;
      closeModal();
      if (res.queued) toast(tr('storage.m082', { n: res.queued }));
      else if (res.skipped) toast(tr('storage.m083', { n: res.skipped }));
      await Promise.all([refreshTransfers(), refreshTracks(), refreshCleanup().catch(function () {})]);
      goStorageTab('transfers');
    } catch (e) { notifyError(e); }
  }

  function removeOriginals(ids) {
    if (!ids || !ids.length) ids = originalsSelectedIds();
    if (!ids.length) { toast(tr('storage.m078')); return; }
    confirmBox(tr('storage.m084', { n: ids.length }), tr('storage.m085'), tr('storage.m076'), true, function (ok) {
      if (!ok) return;
      api('/api/admin/originals/remove', { method: 'POST', body: { trackIds: ids }, timeoutMs: 60000 }).then(async function (res) {
        ui.origSelected = {};
        ui.batchMode.orig = false;
        await Promise.all([refreshTracks(), refreshTransfers(), refreshCleanup().catch(function () {})]);
        if (res.warnings && res.warnings.length) {
          toast(res.warnings[0]);
          goStorageTab('cleanup');
          return;
        }
        toast(tr('storage.m086', { n: res.removed || 0 }));
        renderStoragePage();
      }).catch(function (e) { notifyError(e); });
    });
  }

  function showEnqueueResult(title, res) {
    var reasons = res.skipReasons || {};
    var codes = Object.keys(reasons);
    if (!codes.length) {
      toast(tr('storage.m033', { queued: res.queued || 0 }));
      return;
    }
    var rows = codes.map(function (code) {
      return '<div class="kv-row"><span>' + esc(skipReasonLabel(code)) + '</span><b>' + reasons[code] + '</b></div>';
    }).join('');
    openModal(
      modalHead(title, tr('storage.m034', { queued: res.queued || 0, skipped: res.skipped || 0 })) +
      '<div class="modal-body"><div class="kv-list">' + rows + '</div></div>' +
      '<div class="modal-foot"><button class="btn btn-primary" data-action="modal-close">' + tr('library.m079') + '</button></div>'
    );
  }

  async function retryAllTransfers() {
    try {
      var res = await api('/api/admin/transfers/retry', { method: 'POST', body: {}, timeoutMs: 20000 });
      toast(tr('storage.m035', { n: res.queued || 0 }));
      await refreshTransfers();
    } catch (e) { notifyError(e); }
  }

  function openClearTransfers() {
    openModal(
      modalHead(tr('storage.m012'), tr('storage.m040')) +
      '<div class="modal-body"><p class="hint">' + tr('storage.m037') + '</p></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-danger" data-action="transfer-clear-confirm">' + tr('storage.m012') + '</button></div>'
    );
  }

  async function clearAllTransfers() {
    try {
      var res = await api('/api/admin/transfers/clear-failed', { method: 'POST', body: {}, timeoutMs: 20000 });
      closeModal();
      toast(tr('storage.m038', { n: res.removed || 0 }));
      await Promise.all([refreshTransfers(), refreshTracks()]);
    } catch (e) { notifyError(e); }
  }

  function openClearDoneTransfers() {
    openModal(
      modalHead(tr('storage.m106')) +
      '<div class="modal-body"><p class="hint">' + tr('storage.m107') + '</p></div>' +
      '<div class="modal-foot"><button class="btn" data-action="modal-close">' + tr('library.m045') + '</button><button class="btn btn-danger" data-action="transfer-clear-done-confirm">' + tr('storage.m106') + '</button></div>'
    );
  }

  async function clearDoneTransfers() {
    try {
      var res = await api('/api/admin/transfers/clear-done', { method: 'POST', body: {}, timeoutMs: 20000 });
      closeModal();
      toast(tr('storage.m108', { n: res.removed || 0 }));
      await Promise.all([refreshTransfers(), refreshTracks()]);
    } catch (e) { notifyError(e); }
  }

  async function uploadAsset(kind, file) {
    var form = new FormData();
    form.append('file', file, file.name);
    return api('/api/admin/assets/' + kind, { method: 'POST', body: form });
  }

  async function applyFontSettings() {
    var f = state.settings.appearance.font;
    if (f.source === 'system') {
      await persistSettingsNow();
      render();
      toast(tr('fontbg.m001'));
      return;
    }
    if (f.source === 'local') {
      var family = (($('#font-family-local') || {}).value || f.family || '').trim() || 'CustomFont';
      var url = f.url || '';
      if (ui.fontFile) {
        try {
          var uploaded = await uploadAsset('font', ui.fontFile);
          url = uploaded.url;
          f.fileName = ui.fontFile.name;
          ui.fontFile = null;
        } catch (e) { notifyError(e); return; }
      }
      if (!url && !f.dataUrl) { toast(tr('fontbg.m002')); return; }
      f.url = url;
      f.family = family;
    } else {
      var urlInput = $('#font-url');
      var famInput = $('#font-family-url');
      var fontURL = (urlInput ? urlInput.value : f.url || '').trim();
      var fontFam = (famInput ? famInput.value : f.family || '').trim();
      if (!fontURL) { toast(tr('fontbg.m004') + ' URL'); return; }
      if (f.source === 'mirror') {
        try {
          var mirrored = await api('/api/admin/assets/font-url', { method: 'POST', body: { url: fontURL } });
          f.url = mirrored.url;
          f.source = 'url';
        } catch (e) { notifyError(e); return; }
      } else {
        f.url = fontURL;
      }
      f.family = fontFam || DEFAULT_FONT_FAMILY;
    }
    var saved = await persistSettingsNow();
    if (!saved) return;
    render();
    toast(tr('fontbg.m005'));
  }

  async function saveArtworkSettings() {
    if (!ui.artworkFile) { toast(tr('settings.m261')); return; }
    try {
      var uploaded = await uploadAsset('artwork', ui.artworkFile);
      state.settings.appearance.artwork = uploaded.url;
      ui.artworkFile = null;
      if (!(await persistSettingsNow())) return;
      updateMediaSession();
      render();
      toast(tr('settings.m260'));
    } catch (e) { notifyError(e); }
  }

  async function clearArtwork() {
    if (!state.settings.appearance.artwork) return;
    state.settings.appearance.artwork = '';
    if (!(await persistSettingsNow())) return;
    updateMediaSession();
    render();
    toast(tr('settings.m262'));
  }

  async function saveFaviconSettings() {
    var f = state.settings.appearance.favicon;
    var slots = [['favicon-64', 'icon64'], ['favicon-128', 'icon128'], ['favicon-300', 'icon300']];
    var changed = false;
    for (var i = 0; i < slots.length; i++) {
      var input = $('#' + slots[i][0]);
      var file = input && input.files ? input.files[0] : null;
      if (!file) continue;
      try {
        var uploaded = await uploadAsset('icon', file);
        f[slots[i][1]] = uploaded.url;
        changed = true;
      } catch (e) { notifyError(e); return; }
    }
    if (!changed) { toast(tr('settings.m244')); return; }
    if (!(await persistSettingsNow())) return;
    applyAppearance();
    render();
    toast(tr('settings.m243'));
  }

  async function clearFaviconSlot(key) {
    if (!state.settings.appearance.favicon[key]) return;
    state.settings.appearance.favicon[key] = '';
    if (!(await persistSettingsNow())) return;
    applyAppearance();
    render();
    toast(tr('settings.m243'));
  }

  async function resetFavicon() {
    var f = state.settings.appearance.favicon;
    if (!f.icon64 && !f.icon128 && !f.icon300) return;
    f.icon64 = '';
    f.icon128 = '';
    f.icon300 = '';
    if (!(await persistSettingsNow())) return;
    applyAppearance();
    render();
    toast(tr('settings.m245'));
  }

  async function applyBg() {
    if (!ui.bgTarget) return;
    var scheme = ui.bgTarget.scheme;
    var slot = ui.bgTarget.slot;
    var value = '';
    if (ui.bgMode === 'local') {
      if (!ui.bgFile) { toast(tr('fontbg.m006')); return; }
      try {
        var uploaded = await uploadAsset('bg-' + scheme, ui.bgFile);
        value = uploaded.url;
        ui.bgFile = null;
        revokeBlobUrl(ui.bgDraft);
        ui.bgDraft = value;
      } catch (e) { notifyError(e); return; }
    } else {
      var input = $('#bg-url');
      value = (input ? input.value : '').trim();
      if (!value) { toast(tr('fontbg.m007') + ' URL'); return; }
    }
    state.settings.appearance[scheme][slot] = value;
    var saved = await persistSettingsNow();
    if (!saved) return;
    closeModal();
    render();
    toast(tr('fontbg.m010'));
  }

  /* ---------- 启动 ---------- */

  migrateLegacyRoute();
  applyAppearance();
  bindPlayIdle();

  function maybeShowArm64Notice() {
    if (state.serverArch !== 'arm64') return;
    var key = 'tmr.arm64Notice.v1';
    try { if (localStorage.getItem(key)) return; } catch (e) { return; }
    setTimeout(function () {
      if (activeModalLayers().length) return;
      openModal(
        modalHead(tr('notice.m001'), '') +
        '<div class="modal-body"><p>' + tr('notice.m002') + '</p><p><a href="https://github.com/csdeTR/tinymr/issues" target="_blank" rel="noopener">github.com/csdeTR/tinymr/issues</a></p></div>' +
        '<div class="modal-foot"><button class="btn btn-primary" data-action="modal-close">' + tr('notice.m003') + '</button></div>'
      );
      var modal = $('#veil-root .modal');
      if (modal) {
        modal._tmrOnClose = function () {
          try { localStorage.setItem(key, '1'); } catch (e) { /* 忽略 */ }
        };
      }
    }, 500);
  }

  async function boot() {
    cacheHandleBoot();
    try {
      var data = await api('/api/bootstrap');
      state.admin.setup = !!data.setup;
      state.loggedIn = !!data.authenticated;
      state.admin.username = data.username || '';
      adaptSettings(data.settings || {});
      state.lowMemory = data.lowMemory || { active: false, memoryLimitBytes: 0 };
      state.serverVersion = data.version || APP_VERSION;
      state.serverArch = data.arch || '';
      adminState.settingsBaseline = settingsPayload();
      applyAppearance();
      state.booted = true;
      maybeShowArm64Notice();
      var r = routeName();
      if (!data.setup) {
        if (r !== 'admin/setup') { navigate('/admin/setup'); return; }
        render();
        return;
      }
      if (data.setup && r === 'admin/setup') {
        navigate('/admin/queue');
        return;
      }
      if (r.indexOf('admin') === 0 && !data.authenticated) {
        navigate('/admin/login');
        return;
      }
      if (r.indexOf('admin') === 0 && data.authenticated && typeof refreshAdmin === 'function') {
        await refreshAdmin();
        if (r === 'admin/storage') await refreshTransfers();
      }
      if (r === 'play') await pingPlay();
      ui.route = r;
      render();
    } catch (e) {
      $('#app').innerHTML = '<div class="auth"><div class="auth-card card"><h1>' + tr('app.m001') + '</h1><p class="sub">' + esc(e.message || '') + '</p><p class="hint">' + tr('app.m002') + '</p></div></div>';
    }
  }

  function startPoller() {
    var playCounter = 0;
    ui.tickTimer = setInterval(tick, 1000);
    setInterval(function () {
      healthTick();
      var r = routeName();
      if (document.hidden) {
        if (r === 'play') {
          playCounter += 1;
          if (playCounter % 15 === 0) pingPlay();
        }
        return;
      }
      if (r === 'play') {
        playCounter += 1;
        if (playCounter % 2 === 0) pingPlay();
      } else if (r.indexOf('admin') === 0 && state.loggedIn && typeof pollAdmin === 'function') {
        pollAdmin();
        pollTranscodes();
      }
    }, 1000);
  }

  document.addEventListener('visibilitychange', function () {
    if (document.hidden) return;
    if (routeName() === 'play') pingPlay();
    updateMediaSession();
  });

  window.addEventListener('pageshow', function (e) {
    if (!e.persisted || routeName() !== 'play') return;
    playTabs.restore = true;
    destroyPlayer();
    playTabEnter();
    pingPlay();
  });

  window.addEventListener('pagehide', function (e) {
    cancelCacheClear();
    resetCacheRetry();
    flushSettingsOnHide();
    releasePlayOwner();
    if (e.persisted) {
      playTabs.restore = true;
      return;
    }
    leavePresence();
    if (!playTabs.registered) return;
    var remaining = playTabUnregister();
    if (remaining > 0) return;
    try { localStorage.setItem(CACHE_CLEAR_PENDING, '1'); } catch (err) { /* 忽略 */ }
    clearLocalCache('pagehide');
  });
  boot();
  startPoller();
})();
