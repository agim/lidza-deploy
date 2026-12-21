import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import { ProcessMemory } from './ProcessMemory';

const api = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn() }));
const toast = vi.hoisted(() => vi.fn());
vi.mock('../lib/api', () => api);
vi.mock('./ToastProvider', () => ({ useToast: () => toast }));
afterEach(() => { cleanup(); vi.clearAllMocks(); });

const view = { memory_mib: 1024, default_mib: 1024, min_mib: 256, max_mib: 65536, host_mib: 32768, processes: ['web', 'jobs'], supported: true };

it('raises the memory of every process and says the application restarts', async () => {
  api.get.mockResolvedValue(view);
  api.put.mockResolvedValue({ ...view, memory_mib: 2048, apply: { message: 'Settings saved. Restarting the application with them.' } });
  render(<ProcessMemory appID="budget" />);
  expect(await screen.findByText(/Each process \(web, jobs\) may use 1 GiB \(2 GiB together\) of the server's 32\.0 GiB/)).toBeInTheDocument();
  expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
  fireEvent.change(screen.getByLabelText('Memory per process in MiB'), { target: { value: '2048' } });
  fireEvent.click(screen.getByRole('button', { name: 'Save' }));
  await waitFor(() => expect(api.put).toHaveBeenCalledWith('control/native-apps/budget/memory', { memory_mib: 2048 }));
  await waitFor(() => expect(toast).toHaveBeenCalledWith('Settings saved. Restarting the application with them.'));
  expect(screen.getByText(/may use 2 GiB/)).toBeInTheDocument();
});

it('explains why an application cannot be changed here', async () => {
  api.get.mockResolvedValue({ ...view, supported: false, reason: 'applications adopted from existing host configuration keep the limits of their own services' });
  render(<ProcessMemory appID="legacy" />);
  expect(await screen.findByText(/keep the limits of their own services/)).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument();
});
