import { useEffect, useState } from 'react';
import { Plus, Trash2 } from 'lucide-react';
import { get, put } from '../lib/api';
import { useToast } from './ToastProvider';
import { Button, Card, ErrorBanner, Field, Loading, SectionHeader } from './ui';

interface View { headers: Record<string, string>; allowed: string[]; supported: boolean; reason?: string; applied?: string; hostnames: string[] }

/** Values most sites can take as they are; a Content-Security-Policy depends on the site and is left to the operator. */
export const RECOMMENDED_HEADERS: Record<string, string> = {
  'Strict-Transport-Security': 'max-age=31536000',
  'X-Content-Type-Options': 'nosniff',
  'X-Frame-Options': 'SAMEORIGIN',
  'Referrer-Policy': 'strict-origin-when-cross-origin',
};

const message = (reason: unknown) => reason instanceof Error ? reason.message : String(reason);

/**
 * ResponseHeaders edits the response headers the server adds to every
 * response of a native application's hostnames: the security headers a
 * static site cannot set itself.
 */
export function ResponseHeaders({ appID, disabled }: { appID: string; disabled?: boolean }) {
  const notify = useToast();
  const [view, setView] = useState<View>();
  const [rows, setRows] = useState<Array<[string, string]>>([]);
  const [adding, setAdding] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const path = `control/native-apps/${encodeURIComponent(appID)}/response-headers`;
  // An answer without the lists (an agent that does not know the setting) is shown as not available.
  const accept = (raw: Partial<View> | undefined) => {
    const next: View = { headers: raw?.headers || {}, allowed: raw?.allowed || [], supported: Boolean(raw?.supported && raw?.allowed), reason: raw?.reason || (raw?.allowed ? undefined : "this server's agent does not offer the setting yet; update it"), applied: raw?.applied, hostnames: raw?.hostnames || [] };
    setView(next); setRows(Object.entries(next.headers).sort(([a], [b]) => a.localeCompare(b)));
  };
  useEffect(() => { setView(undefined); get<Partial<View>>(path).then(accept).catch(reason => setError(message(reason))); }, [appID]);
  if (!view) return error ? <Card className="form-card"><SectionHeader title="Response headers" /><ErrorBanner>{error}</ErrorBanner></Card> : <Card className="form-card"><Loading label="Loading response headers…" /></Card>;
  const header = <SectionHeader title="Response headers" description={`Headers the server adds to every response of ${view.hostnames.join(', ') || 'this application'}: the security headers a site cannot set itself.`} />;
  if (!view.supported) return <Card className="form-card" data-response-headers={appID}>{header}<p className="muted-copy">Not available for this application: {view.reason}.</p></Card>;
  const used = new Set(rows.map(([name]) => name));
  const free = view.allowed.filter(name => !used.has(name));
  const saved = JSON.stringify(Object.entries(view.headers || {}).sort(([a], [b]) => a.localeCompare(b)));
  const dirty = JSON.stringify([...rows].sort(([a], [b]) => a.localeCompare(b))) !== saved;
  const missing = Object.keys(RECOMMENDED_HEADERS).filter(name => !used.has(name));
  const save = async () => {
    setBusy(true); setError('');
    try {
      accept(await put<Partial<View>>(path, { headers: Object.fromEntries(rows.filter(([, value]) => value.trim())) }));
      notify('Response headers saved; the server sends them now.');
    } catch (reason) { setError(message(reason)); } finally { setBusy(false); }
  };
  return <Card className="form-card response-headers" data-response-headers={appID}>
    {header}
    {error && <ErrorBanner>{error}</ErrorBanner>}
    <fieldset disabled={disabled || busy}>
      {rows.length === 0 && <p className="muted-copy">No response headers are set.</p>}
      {rows.map(([name, value], index) => <Field key={name} label={name}><div className="input-action">
        <input aria-label={name} autoComplete="off" spellCheck={false} value={value} onChange={event => setRows(current => current.map((row, i) => i === index ? [row[0], event.target.value] : row))} />
        <Button type="button" aria-label={`Remove ${name}`} onClick={() => setRows(current => current.filter((_, i) => i !== index))}><Trash2 size={15} />Remove</Button>
      </div></Field>)}
      {rows.some(([name]) => name === 'Content-Security-Policy') && <p className="muted-copy" role="note">A Content-Security-Policy that leaves out a script, style or frame source the site uses stops it from loading. Content-Security-Policy-Report-Only tries the same policy without enforcing it.</p>}
      <div className="response-headers-actions">
        {free.length > 0 && <Field label="Add a header"><div className="input-action">
          <select aria-label="Add a header" value={adding} onChange={event => setAdding(event.target.value)}><option value="">Choose a header…</option>{free.map(name => <option key={name}>{name}</option>)}</select>
          <Button type="button" disabled={!adding} onClick={() => { setRows(current => [...current, [adding, RECOMMENDED_HEADERS[adding] || '']]); setAdding(''); }}><Plus size={15} />Add</Button>
        </div></Field>}
        {missing.length > 0 && <Button type="button" onClick={() => setRows(current => [...current, ...missing.map(name => [name, RECOMMENDED_HEADERS[name]] as [string, string])])}>Add the recommended security headers</Button>}
      </div>
      <div className="response-headers-actions"><Button type="button" variant="primary" disabled={!dirty || rows.some(([, value]) => !value.trim())} onClick={() => { void save(); }}>Save response headers</Button></div>
    </fieldset>
  </Card>;
}
