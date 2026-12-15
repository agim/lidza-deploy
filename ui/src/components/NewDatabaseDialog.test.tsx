import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import { NewDatabaseDialog } from './NewDatabaseDialog';

const api = vi.hoisted(() => ({ post: vi.fn() }));
const toast = vi.hoisted(() => vi.fn());
vi.mock('../lib/api', () => api);
vi.mock('./ToastProvider', () => ({ useToast: () => toast }));

afterEach(() => { cleanup(); vi.clearAllMocks(); });

const apps = [{ id: 'shop', server_id: 'edge', native: { runtime: 'rails' } }, { id: 'api', server_id: 'edge' }, { id: 'site', server_id: 'edge', native: { runtime: 'static' } }];

it('creates a database for the chosen application under the named variable', async () => {
  api.post.mockResolvedValue({ resource: 'shop-db1', database: 'app_shop_queue', env_key: 'QUEUE_DATABASE_URL', apply: { message: 'Settings saved. Restarting the application with them.' } });
  const onCreated = vi.fn();
  render(<NewDatabaseDialog apps={apps} serverName={() => 'Production'} onCreated={onCreated} />);
  fireEvent.click(screen.getByRole('button', { name: 'New database' }));
  // A static site cannot use a database.
  expect(screen.getByRole('option', { name: 'shop · Production' })).toBeInTheDocument();
  expect(screen.queryByRole('option', { name: 'site · Production' })).not.toBeInTheDocument();
  fireEvent.change(screen.getByLabelText('Application'), { target: { value: 'shop' } });
  fireEvent.change(screen.getByLabelText('Environment variable'), { target: { value: 'queue_database_url' } });
  fireEvent.click(screen.getByRole('button', { name: 'Create database' }));
  await waitFor(() => expect(api.post).toHaveBeenCalledWith('control/apps/shop/databases', { env_key: 'QUEUE_DATABASE_URL' }));
  await waitFor(() => expect(onCreated).toHaveBeenCalled());
  expect(toast).toHaveBeenCalledWith(expect.stringContaining('its URL is in QUEUE_DATABASE_URL'));
});

it('refuses a name that is not a database variable and shows the server refusal', async () => {
  render(<NewDatabaseDialog apps={apps} serverName={() => 'Production'} onCreated={() => {}} />);
  fireEvent.click(screen.getByRole('button', { name: 'New database' }));
  fireEvent.change(screen.getByLabelText('Application'), { target: { value: 'api' } });
  for (const bad of ['DATABASE_URL', 'QUEUE_URL', 'QUEUE DATABASE_URL']) {
    fireEvent.change(screen.getByLabelText('Environment variable'), { target: { value: bad } });
    fireEvent.click(screen.getByRole('button', { name: 'Create database' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('ending in _DATABASE_URL');
  }
  expect(api.post).not.toHaveBeenCalled();
  api.post.mockRejectedValue(new Error('QUEUE_DATABASE_URL already has a value; choose another variable name or delete that variable first'));
  fireEvent.change(screen.getByLabelText('Environment variable'), { target: { value: 'QUEUE_DATABASE_URL' } });
  fireEvent.click(screen.getByRole('button', { name: 'Create database' }));
  expect(await screen.findByText(/already has a value/)).toBeInTheDocument();
  expect(screen.getByRole('button', { name: 'Create database' })).toBeInTheDocument();
});
