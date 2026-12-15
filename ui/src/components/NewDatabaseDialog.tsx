import * as AlertDialog from '@radix-ui/react-alert-dialog';
import { type FormEvent, useEffect, useId, useState } from 'react';
import { Plus } from 'lucide-react';
import { post } from '../lib/api';
import { useToast } from './ToastProvider';
import { Button } from './ui';

interface AppChoice { id: string; server_id: string; native?: { runtime?: string } }
interface Added { resource?: string; database?: string; env_key?: string; apply?: { message?: string } }

export const DATABASE_VARIABLE = /^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*_DATABASE_URL$/;

/**
 * NewDatabaseDialog creates an additional PostgreSQL database for an
 * existing application: the operator picks the application and names the
 * environment variable that receives the database's URL. The server creates
 * the database and writes the variable; the URL never comes back here.
 */
export function NewDatabaseDialog({ apps, serverName, onCreated }: { apps: AppChoice[]; serverName: (id: string) => string; onCreated: () => void }) {
  const notify = useToast();
  const appField = useId(), keyField = useId();
  const [open, setOpen] = useState(false);
  const [app, setApp] = useState('');
  const [key, setKey] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  useEffect(() => { if (!open) { setApp(''); setKey(''); setBusy(false); setError(''); } }, [open]);
  // A static site has no process to read a database.
  const choices = apps.filter(item => item.native?.runtime !== 'static');
  const name = key.trim().toUpperCase();
  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!app) { setError('Choose the application that will use the database.'); return; }
    if (!DATABASE_VARIABLE.test(name) || name === 'DATABASE_URL') { setError('Name the variable in capitals, ending in _DATABASE_URL, for example QUEUE_DATABASE_URL.'); return; }
    setBusy(true); setError('');
    try {
      const added = await post<Added>(`control/apps/${encodeURIComponent(app)}/databases`, { env_key: name });
      notify(added.apply?.message ? `Database created; its URL is in ${name}. ${added.apply.message}` : `Creating the database; its URL will be in ${name} and the application redeploys with it.`);
      setOpen(false);
      onCreated();
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : String(reason));
    } finally { setBusy(false); }
  };
  return <AlertDialog.Root open={open} onOpenChange={value => { if (!busy) setOpen(value); }}>
    <AlertDialog.Trigger asChild><Button type="button" variant="primary" disabled={!choices.length}><Plus size={16} />New database</Button></AlertDialog.Trigger>
    <AlertDialog.Portal><AlertDialog.Overlay className="dialog-overlay" /><AlertDialog.Content className="dialog">
      <form className="form-stack dialog-form" onSubmit={submit} aria-busy={busy || undefined}>
        <AlertDialog.Title>New database</AlertDialog.Title>
        <AlertDialog.Description>Creates a PostgreSQL database on the application's server, puts its URL in the variable you name and restarts the application with it. The database is backed up and removed with the application like its first one.</AlertDialog.Description>
        <label className="field" htmlFor={appField}><span className="field-label">Application</span>
          <select id={appField} value={app} disabled={busy} onChange={event => setApp(event.target.value)} required>
            <option value="">Choose an application</option>
            {choices.map(item => <option key={item.id} value={item.id}>{item.id} · {serverName(item.server_id)}</option>)}
          </select>
        </label>
        <label className="field" htmlFor={keyField}><span className="field-label">Environment variable</span>
          <input id={keyField} value={key} disabled={busy} onChange={event => setKey(event.target.value)} placeholder="QUEUE_DATABASE_URL" autoComplete="off" spellCheck={false} aria-describedby={`${keyField}-hint`} required />
        </label>
        <p className="field-hint" id={`${keyField}-hint`}>The application reads the database's URL from this variable. A variable that already has a value is not replaced.</p>
        {error && <p className="field-error" role="alert">{error}</p>}
        <div className="dialog-actions"><AlertDialog.Cancel asChild><Button type="button" disabled={busy}>Cancel</Button></AlertDialog.Cancel><Button type="submit" variant="primary" pending={busy}>Create database</Button></div>
      </form>
    </AlertDialog.Content></AlertDialog.Portal>
  </AlertDialog.Root>;
}
