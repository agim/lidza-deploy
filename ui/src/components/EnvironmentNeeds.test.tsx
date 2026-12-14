import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import { EnvironmentNeeds, randomSecret } from './EnvironmentNeeds';

const api = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }));
vi.mock('../lib/api', () => api);

afterEach(() => { cleanup(); vi.clearAllMocks(); });

const variables = [
  { name: 'QUEUE_DATABASE_URL', needed: true, secret: false, files: ['config/database.yml'], set: false },
  { name: 'BACKUP_KEY', needed: false, secret: true, files: ['app/services/backups/crypto.rb'], set: false },
  { name: 'SESSION_SECRET', needed: false, secret: true, files: ['config/app.rb'], set: true },
  { name: 'FEATURE_FLAG', needed: false, secret: false, files: ['app/models/flag.rb'], set: false },
  { name: 'ALREADY_IN_FORM', needed: true, secret: false, files: ['config/x.rb'], set: false },
];

it('lists what an application reads and has not set, and generates only secrets that have no value', async () => {
  api.get.mockResolvedValue({ repository: 'acme/shop', branch: 'main', commit: 'abc', variables, rails_credentials: { file: 'config/credentials.yml.enc', read: true, state: 'wrong' } });
  const onAdd = vi.fn();
  render(<EnvironmentNeeds appID="shop" present={['ALREADY_IN_FORM']} onAdd={onAdd} />);
  expect(await screen.findByText('QUEUE_DATABASE_URL')).toBeInTheDocument();
  expect(api.get).toHaveBeenCalledWith('control/apps/shop/environment/needs');
  expect(screen.getByRole('alert')).toHaveTextContent('RAILS_MASTER_KEY does not open config/credentials.yml.enc');
  // A set variable and one already in the form are not offered.
  expect(screen.queryByText('SESSION_SECRET')).not.toBeInTheDocument();
  expect(screen.queryByText('ALREADY_IN_FORM')).not.toBeInTheDocument();
  // A URL cannot be generated; a key can.
  expect(screen.queryByRole('button', { name: 'Generate QUEUE_DATABASE_URL' })).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole('button', { name: 'Generate BACKUP_KEY' }));
  expect(onAdd).toHaveBeenCalledTimes(1);
  expect(onAdd.mock.calls[0][0]).toBe('BACKUP_KEY');
  expect(onAdd.mock.calls[0][1]).toMatch(/^[0-9a-f]{64}$/);
  fireEvent.click(screen.getByRole('button', { name: 'Add QUEUE_DATABASE_URL' }));
  expect(onAdd).toHaveBeenLastCalledWith('QUEUE_DATABASE_URL', '');
  expect(screen.getByText(/Also read, with a fallback in the code \(1\)/)).toBeInTheDocument();
});

it('tests the master key typed in the new-application form against the repository', async () => {
  api.get.mockResolvedValue({ repository: 'acme/shop', branch: 'main', commit: 'abc', variables: [], rails_credentials: { file: 'config/credentials.yml.enc', read: true } });
  api.post.mockResolvedValue({ state: 'wrong' });
  const repository = { repository: 'acme/shop', branch: 'main', installation: 7 };
  const { rerender } = render(<EnvironmentNeeds repository={repository} present={[]} onAdd={() => {}} />);
  expect(await screen.findByRole('alert')).toHaveTextContent('no RAILS_MASTER_KEY is set');
  expect(api.get).toHaveBeenCalledWith('control/repos/environment?repository=acme%2Fshop&branch=main&directory=&installation=7');
  expect(api.post).not.toHaveBeenCalled();
  const key = '0123456789abcdef0123456789abcdef';
  rerender(<EnvironmentNeeds repository={{ ...repository, masterKey: key }} present={[]} onAdd={() => {}} />);
  await waitFor(() => expect(api.post).toHaveBeenCalledWith('control/repos/rails-master-key', { repository: 'acme/shop', branch: 'main', directory: '', installation: 7, key }));
  await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('does not open config/credentials.yml.enc'));
  api.post.mockResolvedValue({ state: 'opens' });
  rerender(<EnvironmentNeeds repository={{ ...repository, masterKey: 'fedcba9876543210fedcba9876543210' }} present={[]} onAdd={() => {}} />);
  expect(await screen.findByText(/RAILS_MASTER_KEY opens config\/credentials.yml.enc/)).toBeInTheDocument();
});

it('shows nothing when the code needs nothing more, and generates distinct secrets', async () => {
  api.get.mockResolvedValue({ repository: 'acme/shop', branch: 'main', commit: 'abc', variables: [] });
  const { container } = render(<EnvironmentNeeds appID="shop" present={[]} onAdd={() => {}} />);
  await waitFor(() => expect(container.querySelector('[role="status"]')).toBeNull());
  expect(container.querySelector('.env-needs')).toBeNull();
  expect(randomSecret()).not.toBe(randomSecret());
});

it('says why the list could not be made', async () => {
  api.get.mockRejectedValue(new Error('GitHub installation is disconnected'));
  render(<EnvironmentNeeds appID="shop" present={[]} onAdd={() => {}} />);
  expect(await screen.findByText(/could not be listed: GitHub installation is disconnected/)).toBeInTheDocument();
});
