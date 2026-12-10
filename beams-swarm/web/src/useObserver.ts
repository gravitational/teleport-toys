import { useCallback, useEffect, useRef, useState } from 'react';
import type { Launch, Run, RunSummary, Workspace } from './types';

type ObserverSnapshot = { runs: Run[]; workspace?: Workspace; launches?: Launch[] };
const refreshInterval = 5_000;
const staleAfter = 15_000;
const streamRefreshLimit = 12_000;
const streamQuietLimit = 30_000;

export class HTTPError extends Error {
  constructor(readonly status: number, message: string, readonly body?: unknown) { super(message); }
}
export async function readJSON<T>(url: string, signal?: AbortSignal): Promise<T> {
  const response = await fetch(url, { signal, cache: 'no-store' });
  if (!response.ok) throw new HTTPError(response.status, response.status === 404 ? 'Not found.' : `Could not load data (${response.status}).`);
  return response.json();
}
// postJSON sends a dashboard write. The JSON content type is required: it
// forces a CORS preflight that the server never answers.
export async function postJSON<T>(url: string, body: unknown): Promise<T> {
  const response = await fetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
  const text = await response.text();
  let parsed: unknown;
  try { parsed = text ? JSON.parse(text) : undefined; } catch { parsed = undefined; }
  if (!response.ok) {
    const message = (parsed as { error?: string } | undefined)?.error || (parsed === undefined ? text.trim() : '') || `Request failed (${response.status}).`;
    throw new HTTPError(response.status, message, parsed);
  }
  return parsed as T;
}

export function useObserver() {
  const [live, setLive] = useState<Run[]>([]);
  const [launches, setLaunches] = useState<Launch[]>([]);
  const [history, setHistory] = useState<RunSummary[]>([]);
  const [historyLoaded, setHistoryLoaded] = useState(false);
  const [workspace, setWorkspace] = useState<Workspace>({ researchers: [], experiments: [] });
  const [workspaceLoaded, setWorkspaceLoaded] = useState(false);
  const [workspaceError, setWorkspaceError] = useState('');
  const [connected, setConnected] = useState(false);
  const [disconnected, setDisconnected] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [lastSnapshot, setLastSnapshot] = useState<number>();
  const [historyError, setHistoryError] = useState('');
  const [liveError, setLiveError] = useState('');
  const membership = useRef('');
  const historyRequest = useRef<AbortController | null>(null);
  const refreshHistory = useCallback(async () => {
    historyRequest.current?.abort();
    const controller = new AbortController();
    historyRequest.current = controller;
    try {
      const rows = await readJSON<RunSummary[]>('/api/runs', controller.signal);
      if (!controller.signal.aborted) { setHistory(rows); setHistoryLoaded(true); setHistoryError(''); }
    } catch (error) {
      if (!controller.signal.aborted) { setHistoryLoaded(true); setHistoryError(error instanceof Error ? error.message : 'Could not load run history.'); }
    }
  }, []);

  const acceptWorkspace = useCallback((value: Workspace) => {
    if (!Array.isArray(value.researchers) || !Array.isArray(value.experiments)) throw new Error('Invalid workspace snapshot.');
    setWorkspace(value); setWorkspaceLoaded(true); setWorkspaceError(value.error || '');
  }, []);
  const refreshWorkspace = useCallback(async () => {
    try { acceptWorkspace(await readJSON<Workspace>('/api/workspace')); } catch { /* The event stream refreshes it shortly. */ }
  }, [acceptWorkspace]);

  useEffect(() => {
    const controller = new AbortController();
    let receivedStream = false;
    let receivedWorkspace = false;
    let streamVersion = 0;
    let streamHealthy = false;
    let lastStreamAt = Date.now();
    let lastDataAt = Date.now();
    let offline = !navigator.onLine;
    let events: EventSource | undefined;
    let pollingTimer: ReturnType<typeof setInterval> | undefined;
    let pollingRequest: AbortController | undefined;
    const accept = (runs: Run[]) => {
      if (!Array.isArray(runs)) throw new Error('Invalid live snapshot.');
      lastDataAt = Date.now();
      setLive(runs); setLoaded(true); setLastSnapshot(lastDataAt); setLiveError(''); setDisconnected(false);
      const signature = runs.map(r => r.id + ':' + r.state).sort().join('|');
      if (signature !== membership.current) { membership.current = signature; void refreshHistory(); }
    };
    void refreshHistory();
    void readJSON<Workspace>('/api/workspace', controller.signal).then(value => {
      if (!controller.signal.aborted && !receivedWorkspace) acceptWorkspace(value);
    }).catch(error => {
      if (!controller.signal.aborted && !receivedWorkspace) { setWorkspaceLoaded(true); setWorkspaceError(error instanceof Error ? error.message : 'Could not load researcher pool.'); }
    });
    void readJSON<Run[]>('/api/live', controller.signal).then(runs => {
      if (!controller.signal.aborted && !receivedStream) accept(runs);
    }).catch(error => {
      if (!controller.signal.aborted && !receivedStream) {
        setLoaded(true); setLiveError(error instanceof Error ? error.message : 'Could not load active runs.');
      }
    });
    const acceptSnapshot = (payload: ObserverSnapshot) => {
      if (!Array.isArray(payload.runs)) throw new Error('Invalid live snapshot.');
      if (payload.workspace) { acceptWorkspace(payload.workspace); receivedWorkspace = true; }
      if (Array.isArray(payload.launches)) setLaunches(payload.launches);
      receivedStream = true;
      accept(payload.runs);
    };
    // Ordinary HTTP requests keep the page current when a hosted proxy drops
    // or buffers its event stream. Never let a delayed poll replace newer SSE.
    const pollSnapshot = async () => {
      if (controller.signal.aborted || offline || pollingRequest) return;
      const request = new AbortController();
      pollingRequest = request;
      const version = streamVersion;
      const timeout = setTimeout(() => request.abort(), 8_000);
      try {
        const payload = await readJSON<ObserverSnapshot>('/api/snapshot', request.signal);
        if (!controller.signal.aborted && !request.signal.aborted && version === streamVersion) {
          acceptSnapshot(payload);
          void refreshHistory();
        }
      } catch { /* Keep the last good snapshot; the freshness timer warns if needed. */ }
      finally {
        clearTimeout(timeout);
        if (pollingRequest === request) pollingRequest = undefined;
      }
    };
    const startPolling = () => {
      if (pollingTimer !== undefined || offline) return;
      pollingTimer = setInterval(() => void pollSnapshot(), refreshInterval);
      void pollSnapshot();
    };
    const stopPolling = () => {
      clearInterval(pollingTimer); pollingTimer = undefined;
      pollingRequest?.abort();
    };
    const disconnect = () => {
      streamHealthy = false; setConnected(false); startPolling();
    };
    const receive = (event: MessageEvent<string>) => {
      if (controller.signal.aborted || offline) return;
      try {
        acceptSnapshot(JSON.parse(event.data) as ObserverSnapshot);
        streamVersion++; lastStreamAt = Date.now(); streamHealthy = true;
        setConnected(true); setLiveError(''); stopPolling();
      } catch { disconnect(); }
    };
    const connect = () => {
      if (controller.signal.aborted) return;
      events?.close();
      lastStreamAt = Date.now();
      events = new EventSource('/api/events');
      events.addEventListener('live', receive);
      events.onerror = disconnect;
    };
    const wentOffline = () => {
      offline = true; streamHealthy = false; setConnected(false); setDisconnected(true); stopPolling();
    };
    const wentOnline = () => { offline = false; connect(); startPolling(); };
    connect();
    const freshnessTimer = setInterval(() => {
      if (offline) return;
      const now = Date.now();
      if (!streamHealthy || now - lastStreamAt >= streamRefreshLimit) startPolling();
      if (now - lastStreamAt >= streamQuietLimit) { disconnect(); connect(); }
      setDisconnected(now - lastDataAt >= staleAfter);
    }, 1_000);
    window.addEventListener('offline', wentOffline);
    window.addEventListener('online', wentOnline);
    return () => {
      controller.abort(); historyRequest.current?.abort(); events?.close(); stopPolling(); clearInterval(freshnessTimer);
      window.removeEventListener('offline', wentOffline);
      window.removeEventListener('online', wentOnline);
    };
  }, [refreshHistory, acceptWorkspace]);
  const acceptLaunch = useCallback((launch: Launch) => {
    setLaunches(current => [launch, ...current.filter(l => l.id !== launch.id)]);
  }, []);
  return { live, launches, acceptLaunch, history, historyLoaded, workspace, workspaceLoaded, connected, disconnected, loaded, lastSnapshot, error: liveError || historyError || workspaceError, refreshHistory, refreshWorkspace };
}

export function useRun(id: string, live: Run[], loaded: boolean) {
  const [saved, setSaved] = useState<Run>();
  const [error, setError] = useState('');
  const current = live.find(r => r.id === id);
  const lastLive = useRef<Run | undefined>(undefined);
  useEffect(() => { if (current) lastLive.current = current; }, [current]);
  const isLive = Boolean(current);
  useEffect(() => {
    setSaved(undefined); setError('');
    if (!loaded || isLive) return;
    const controller = new AbortController();
    void readJSON<Run>(`/api/runs/${encodeURIComponent(id)}`, controller.signal).then(run => {
      if (!controller.signal.aborted) setSaved(run);
    }).catch(error => {
      if (!controller.signal.aborted) setError(error instanceof Error ? error.message : 'Could not load this run.');
    });
    return () => controller.abort();
  }, [id, isLive, loaded]);
  // Keep the detail mounted while the final saved record replaces a live run.
  // This preserves tab/filter state and expanded local worker results.
  return { run: current ?? (saved?.id === id ? saved : undefined) ?? (lastLive.current?.id === id ? lastLive.current : undefined), error, acceptSaved: setSaved };
}
