const { createApp } = Vue;

const PHASE_LABEL = {
  idle: '等待选择',
  waiting_client: '等待客户端',
  installing: '正在安装',
  recovering: '正在恢复',
  success: '安装完成',
  failed: '安装失败',
};

const MAX_LOG_LINES = 2000;

function logLineClass(raw) {
  const text = raw || '';
  let cls = 'log-line';
  if (text.includes('==>dmp@@ 安装失败') || (text.includes('[dst-wizard') && (text.includes('失败') || text.includes('断开') || text.includes('错误')))) {
    cls += ' log-line-error';
  } else if (text.includes('==>dmp@@ 安装完成') || text.includes('安装完成') || text.includes('恢复成功')) {
    cls += ' log-line-ok';
  } else if (text.startsWith('[dst-wizard')) {
    cls += ' log-line-wizard';
  }
  return cls;
}

function makeLogElement(line) {
  const el = document.createElement('div');
  const text = line && line.text ? line.text : '';
  el.className = logLineClass(text);
  el.textContent = text || '\u00a0';
  return el;
}

function shellQuote(s) {
  return String(s).replace(/'/g, "'\\''");
}

function psQuote(s) {
  return String(s).replace(/'/g, "''");
}

createApp({
  data() {
    return {
      state: {
        phase: 'idle', mode: '', message: '', error: '', attempts: 0, max_attempts: 3,
        started_at: '', install_started_at: '', elapsed_seconds: 0, install_elapsed: 0,
        client_connected: false, traffic: {}, final_traffic: {}, network: {}, server_port: 0,
        client_zip_url: '', github_mirror: '', report_html: '', log_file: '',
      },
      logs: [],
      logNext: 0,
      autoScroll: true,
      clientOS: 'linux',
      ipRefreshing: false,
      busy: false,
      statePolling: false,
      logsPolling: false,
      logModalOpen: false,
      notice: '',
      error: '',
    };
  },
  computed: {
    basePath() {
      const p = window.location.pathname.replace(/\/+$/, '');
      return p || '';
    },
    origin() {
      return window.location.origin;
    },
    configUrl() {
      return `${this.origin}${this.basePath}/client/easytier-client.toml`;
    },
    scriptShUrl() {
      return `${this.origin}${this.basePath}/client/setup-client.sh`;
    },
    scriptPs1Url() {
      return `${this.origin}${this.basePath}/client/setup-client.ps1`;
    },
    logDownloadUrl() {
      return `${this.basePath}/api/logs/download`;
    },
    commands() {
      const cfg = shellQuote(this.configUrl);
      const psCfg = psQuote(this.configUrl);
      const shEnv = [];
      const psEnv = [];
      if (this.state.client_zip_url) {
        shEnv.push(`EASYTIER_ZIP_URL='${shellQuote(this.state.client_zip_url)}'`);
        psEnv.push(`$env:EASYTIER_ZIP_URL='${psQuote(this.state.client_zip_url)}'`);
      }
      if (this.state.github_mirror) {
        shEnv.push(`GITHUB_MIRROR='${shellQuote(this.state.github_mirror)}'`);
        psEnv.push(`$env:GITHUB_MIRROR='${psQuote(this.state.github_mirror)}'`);
      }
      const shPrefix = shEnv.length ? shEnv.join(' ') + ' ' : '';
      const psPrefix = psEnv.length ? psEnv.join('; ') + '; ' : '';
      const linux = `curl -fsSL '${shellQuote(this.scriptShUrl)}' -o /tmp/dst-client-setup.sh && ${shPrefix}bash /tmp/dst-client-setup.sh --config-url '${cfg}'`;
      const windows = `${psPrefix}iwr '${psQuote(this.scriptPs1Url)}' -OutFile "$env:TEMP\\dst-client-setup.ps1"; powershell -NoProfile -ExecutionPolicy Bypass -File "$env:TEMP\\dst-client-setup.ps1" -ConfigUrl '${psCfg}'`;
      return { linux, windows };
    },
    showInlineLogs() {
      return ['installing', 'recovering', 'success', 'failed'].includes(this.state.phase);
    },
    displayTraffic() {
      if (this.state.phase === 'success' && this.state.final_traffic && Object.keys(this.state.final_traffic).length) {
        return this.state.final_traffic;
      }
      return this.state.traffic || {};
    },
  },
  watch: {
    logModalOpen(open) {
      if (open) {
        this.$nextTick(() => {
          this.renderLogContainer(this.$refs.modalLogBox);
          this.scrollLogs();
        });
      }
    },
    showInlineLogs(show) {
      if (show) {
        this.$nextTick(() => {
          this.renderLogContainer(this.$refs.logBox);
          this.scrollLogs();
        });
      }
    },
  },
  methods: {
    phaseLabel(p) { return PHASE_LABEL[p] || p || '-'; },
    buildLogFragment(lines) {
      const frag = document.createDocumentFragment();
      for (const line of lines) frag.appendChild(makeLogElement(line));
      return frag;
    },
    renderLogContainer(el) {
      if (!el) return;
      el.replaceChildren();
      if (this.logs.length) el.appendChild(this.buildLogFragment(this.logs));
    },
    appendToLogContainers(lines) {
      const containers = [this.$refs.logBox, this.$refs.modalLogBox].filter(Boolean);
      for (const el of containers) {
        el.appendChild(this.buildLogFragment(lines));
        while (el.childElementCount > MAX_LOG_LINES) el.removeChild(el.firstElementChild);
      }
    },
    clearLogContainers() {
      [this.$refs.logBox, this.$refs.modalLogBox].forEach((el) => {
        if (el) el.replaceChildren();
      });
    },
    openLogs() {
      this.logModalOpen = true;
    },
    async refreshPublicIP() {
      if (this.ipRefreshing) return;
      this.ipRefreshing = true;
      this.error = '';
      try {
        const resp = await fetch('api/refresh-public-ip', { method: 'POST', cache: 'no-store' });
        const data = await resp.json().catch(() => ({}));
        if (!resp.ok) {
          this.error = data.error || `请求失败 (${resp.status})`;
          return;
        }
        if (data && data.phase) this.state = data;
        const msg = data.public_ip ? `已识别公网 IP: ${data.public_ip}` : '未识别到公网 IP';
        this.notice = msg;
        setTimeout(() => { if (this.notice === msg) this.notice = ''; }, 2500);
      } catch (e) {
        this.error = '公网 IP 检测失败: ' + e.message;
      } finally {
        this.ipRefreshing = false;
      }
    },
    closeLogs() {
      this.logModalOpen = false;
    },
    scrollLogs() {
      if (!this.autoScroll) return;
      [this.$refs.logBox, this.$refs.modalLogBox].forEach((el) => {
        if (el) el.scrollTop = el.scrollHeight;
      });
    },
    onKeydown(e) {
      if (e.key === 'Escape' && this.logModalOpen) this.closeLogs();
    },
    formatBytes(n) {
      n = Number(n || 0);
      if (!n) return '0 B';
      const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
      let i = 0;
      while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
      return `${n.toFixed(i ? 2 : 0)} ${units[i]}`;
    },
    formatDuration(sec) {
      sec = Math.max(0, Math.floor(Number(sec || 0)));
      const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
      return `${h ? h + ' 小时 ' : ''}${h || m ? m + ' 分 ' : ''}${s} 秒`;
    },
    formatTime(s) {
      if (!s) return '-';
      const d = new Date(s);
      if (isNaN(d.getTime())) return s;
      return d.toLocaleString();
    },
    async copy(text) {
      try {
        await navigator.clipboard.writeText(text);
        this.notice = '已复制到剪贴板';
      } catch (e) {
        const ta = document.createElement('textarea');
        ta.value = text;
        document.body.appendChild(ta);
        ta.select();
        document.execCommand('copy');
        document.body.removeChild(ta);
        this.notice = '已复制到剪贴板';
      }
      setTimeout(() => { if (this.notice === '已复制到剪贴板') this.notice = ''; }, 2000);
    },
    async request(url, method = 'GET', body = null) {
      this.error = '';
      try {
        const opts = { method, cache: 'no-store', headers: {} };
        if (body) {
          opts.headers['Content-Type'] = 'application/json';
          opts.body = JSON.stringify(body);
        }
        const resp = await fetch(url, opts);
        const data = await resp.json().catch(() => ({}));
        if (!resp.ok) {
          this.error = data.error || `请求失败 (${resp.status})`;
          if (data.state) this.state = data.state;
          return false;
        }
        if (data && data.phase) this.state = data;
        return true;
      } catch (e) {
        this.error = '请求失败: ' + e.message;
        return false;
      }
    },
    async selectMode(mode) {
      this.busy = true;
      this.notice = '';
      await this.request('api/select', 'POST', { mode });
      this.busy = false;
      this.pollState();
    },
    async trigger() {
      this.busy = true;
      this.error = '';
      await this.request('api/trigger', 'POST');
      this.busy = false;
      this.pollState();
    },
    async pollState() {
      if (this.statePolling || document.hidden) return;
      this.statePolling = true;
      try {
        const resp = await fetch('api/state', { cache: 'no-store' });
        if (resp.ok) {
          const data = await resp.json();
          this.state = data;
        }
      } catch (e) {
      } finally {
        this.statePolling = false;
      }
    },
    async pollLogs() {
      if (this.logsPolling || document.hidden) return;
      this.logsPolling = true;
      try {
        const resp = await fetch(`api/logs?since=${this.logNext}`, { cache: 'no-store' });
        if (!resp.ok) return;
        const data = await resp.json();
        if (typeof data.next === 'number' && data.next < this.logNext) {
          this.logs = [];
          this.logNext = 0;
          this.clearLogContainers();
          return;
        }
        if (data.lines && data.lines.length) {
          const lines = data.lines.length > MAX_LOG_LINES ? data.lines.slice(-MAX_LOG_LINES) : data.lines;
          this.logs.push(...lines);
          if (this.logs.length > MAX_LOG_LINES) this.logs.splice(0, this.logs.length - MAX_LOG_LINES);
          if (typeof data.next === 'number') this.logNext = data.next;
          this.appendToLogContainers(lines);
          this.$nextTick(() => this.scrollLogs());
        } else if (typeof data.next === 'number') {
          this.logNext = data.next;
        }
      } catch (e) {
      } finally {
        this.logsPolling = false;
      }
    },
  },
  mounted() {
    window.addEventListener('keydown', this.onKeydown);
    this.pollState();
    this.pollLogs();
    setInterval(() => this.pollState(), 1000);
    setInterval(() => this.pollLogs(), 1000);
  },
  beforeUnmount() {
    window.removeEventListener('keydown', this.onKeydown);
  },
}).mount('#app');
