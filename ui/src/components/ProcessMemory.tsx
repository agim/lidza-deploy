import { type FormEvent, useEffect, useId, useState } from 'react';
import { get, put } from '../lib/api';
import { useToast } from './ToastProvider';
import { Button, ErrorBanner } from './ui';
import { formatBytes } from '../lib/format';

interface MemoryView { memory_mib: number; default_mib: number; min_mib: number; max_mib: number; host_mib?: number; processes: string[]; supported: boolean; reason?: string; apply?: { message?: string } }

const mib = (value: number) => value >= 1024 && value % 1024 === 0 ? `${value / 1024} GiB` : `${value} MiB`;

/**
 * ProcessMemory sets the memory each process of a native application may
 * use. A process that needs more is stopped by the server, so this is where
 * an application that runs out of memory gets more.
 */
export function ProcessMemory({ appID, disabled }: { appID: string; disabled?: boolean }) {
  const notify = useToast();
  const field = useId();
  const path = `control/native-apps/${encodeURIComponent(appID)}/memory`;
  const [view, setView] = useState<MemoryView>();
  const [value, setValue] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  useEffect(() => {
    let current = true;
    setView(undefined); setError('');
    get<MemoryView>(path).then(result => { if (current) { setView(result); setValue(String(result.memory_mib)); } }).catch(() => {});
    return () => { current = false; };
  }, [path]);
  if (!view) return null;
  const chosen = Number(value);
  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy || !view.supported) return;
    if (!Number.isInteger(chosen) || chosen < view.min_mib || chosen > view.max_mib || view.host_mib && chosen > view.host_mib) { setError(`Choose between ${view.min_mib} and ${Math.min(view.max_mib, view.host_mib || view.max_mib)} MiB.`); return; }
    setBusy(true); setError('');
    try {
      const saved = await put<MemoryView>(path, { memory_mib: chosen });
      setView(saved); setValue(String(saved.memory_mib));
      notify(saved.apply?.message || `Each process may now use ${mib(saved.memory_mib)}.`);
    } catch (reason) { setError(reason instanceof Error ? reason.message : String(reason)); } finally { setBusy(false); }
  };
  const total = view.memory_mib * view.processes.length;
  return <form className="resource-setting process-memory" onSubmit={submit} aria-label="Memory per process">
    <div><strong>Memory per process</strong>
      <p className="muted-copy">{view.supported
        ? `Each process${view.processes.length ? ` (${view.processes.join(', ')})` : ''} may use ${mib(view.memory_mib)} (${mib(total)} together)${view.host_mib ? ` of the server's ${formatBytes(view.host_mib * 1024 * 1024)}` : ''}. A process that needs more is stopped by the server and restarted. Saving restarts the application.`
        : view.reason}</p>
      {error && <ErrorBanner>{error}</ErrorBanner>}
    </div>
    {view.supported && <div className="process-memory-control"><label htmlFor={field} className="sr-only">Memory per process in MiB</label><select id={field} value={value} disabled={disabled || busy} onChange={event => setValue(event.target.value)}>
      {[...new Set([512, 1024, 1536, 2048, 3072, 4096, 6144, 8192, view.memory_mib])].filter(item => item >= view.min_mib && item <= view.max_mib && (!view.host_mib || item <= view.host_mib)).sort((a, b) => a - b).map(item => <option key={item} value={item}>{mib(item)}{item === view.default_mib ? ' (default)' : ''}</option>)}
    </select><Button type="submit" disabled={disabled || busy || chosen === view.memory_mib} pending={busy}>Save</Button></div>}
  </form>;
}
