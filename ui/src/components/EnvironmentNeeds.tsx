import { useEffect, useState } from 'react';
import { KeyRound, Plus, Sparkles } from 'lucide-react';
import { get, post } from '../lib/api';
import { Badge, Button } from './ui';

export interface EnvironmentNeed { name: string; needed: boolean; secret: boolean; files: string[]; set: boolean }
export interface EnvironmentNeedsView {
  repository: string; branch: string; commit: string; variables: EnvironmentNeed[]; partial?: boolean;
  rails_credentials?: { file: string; read: boolean; state?: string };
}

/** The repository a new application is being created from; masterKey is what the operator typed. */
export interface NeedsRepository { repository: string; branch: string; directory?: string; installation?: number; masterKey?: string }

/** randomSecret returns 64 hexadecimal characters (32 random bytes). */
export function randomSecret(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(32)), byte => byte.toString(16).padStart(2, '0')).join('');
}

const railsKeyPattern = /^[a-fA-F0-9]{32}$/;

/**
 * EnvironmentNeeds lists the environment variables an application's code
 * reads and that have no value yet, and offers a random value for the ones
 * that only need to exist. Nothing is saved here: a chosen variable is handed
 * to the surrounding form, and one that already has a value is never offered.
 */
export function EnvironmentNeeds({ appID, repository, present, disabled, onAdd }: {
  appID?: string; repository?: NeedsRepository; present: string[]; disabled?: boolean;
  onAdd: (name: string, value: string) => void;
}) {
  const [view, setView] = useState<EnvironmentNeedsView>();
  const [failed, setFailed] = useState('');
  const [keyState, setKeyState] = useState('');
  const source = appID
    ? `control/apps/${encodeURIComponent(appID)}/environment/needs`
    : repository?.repository && repository.branch
      ? `control/repos/environment?${new URLSearchParams({ repository: repository.repository, branch: repository.branch, directory: repository.directory || '', installation: String(repository.installation || 0) })}`
      : '';
  useEffect(() => {
    let current = true;
    setView(undefined); setFailed('');
    if (!source) return;
    get<EnvironmentNeedsView>(source).then(result => { if (current) setView(result); }).catch(reason => { if (current) setFailed(reason instanceof Error && reason.message ? reason.message : 'the request failed'); });
    return () => { current = false; };
  }, [source]);

  // In the wizard the key is not saved yet: it is tested as typed.
  const typedKey = repository?.masterKey?.trim() || '';
  const credentialsFile = view?.rails_credentials?.file;
  useEffect(() => {
    let current = true;
    setKeyState('');
    if (!repository || !credentialsFile || !railsKeyPattern.test(typedKey)) return;
    const timer = setTimeout(() => {
      post<{ state: string }>('control/repos/rails-master-key', { repository: repository.repository, branch: repository.branch, directory: repository.directory || '', installation: repository.installation || 0, key: typedKey })
        .then(result => { if (current) setKeyState(result.state); }).catch(() => {});
    }, 400);
    return () => { current = false; clearTimeout(timer); };
  }, [repository?.repository, repository?.branch, repository?.directory, repository?.installation, credentialsFile, typedKey]);

  if (failed) return <p className="muted-copy">The variables this application's code reads could not be listed: {failed}</p>;
  if (!view) return source ? <p className="muted-copy" role="status">Reading the repository for the variables its code uses…</p> : null;

  const missing = (view.variables || []).filter(item => !item.set && !present.includes(item.name));
  const first = missing.filter(item => item.needed || item.secret);
  const optional = missing.filter(item => !item.needed && !item.secret);
  const rails = view.rails_credentials;
  const state = appID ? rails?.state || '' : keyState || (rails && !typedKey ? 'missing' : '');
  const keyPresent = present.includes('RAILS_MASTER_KEY');
  const keyProblem = !rails ? '' : state === 'wrong'
    ? `RAILS_MASTER_KEY does not open ${rails.file}. Use the 32 characters of config/master.key that belong to this repository.`
    : state === 'missing' && rails.read && !(appID && keyPresent)
      ? `This application reads ${rails.file}, and no RAILS_MASTER_KEY is set. It needs the 32 characters of config/master.key; that key cannot be generated.`
      : '';
  if (!first.length && !optional.length && !keyProblem && state !== 'opens') return null;

  const row = (item: EnvironmentNeed) => <li key={item.name} className="env-need">
    <div><code>{item.name}</code>{item.needed && <Badge tone="warning">needed to start</Badge>}<small className="field-hint">{item.files.join(', ')}</small></div>
    <div className="cluster">
      {item.secret && <Button type="button" size="sm" disabled={disabled} aria-label={`Generate ${item.name}`} onClick={() => onAdd(item.name, randomSecret())}><Sparkles size={15} />Generate</Button>}
      <Button type="button" size="sm" variant="ghost" disabled={disabled} aria-label={`Add ${item.name}`} onClick={() => onAdd(item.name, '')}><Plus size={15} />Add</Button>
    </div>
  </li>;

  return <section className="env-needs" aria-label="Variables this application's code reads">
    <span className="field-label">Read by the code and not set</span>
    {keyProblem && <div className="alert alert-danger" role="alert"><KeyRound size={18} />{keyProblem}</div>}
    {!keyProblem && state === 'opens' && rails && <p className="muted-copy"><KeyRound size={15} /> RAILS_MASTER_KEY opens {rails.file}.</p>}
    {first.length > 0 && <ul className="env-need-list">{first.map(row)}</ul>}
    {first.some(item => item.secret) && <p className="field-hint">Generate fills in 64 random hexadecimal characters for you to review; it is saved with the form and never replaces an existing value. A variable a provider issues (an API key, a database URL) has to be entered.</p>}
    {optional.length > 0 && <details><summary>Also read, with a fallback in the code ({optional.length})</summary><ul className="env-need-list">{optional.map(row)}</ul></details>}
    {view.partial && <p className="field-hint">The repository is large; only part of it was read.</p>}
  </section>;
}
