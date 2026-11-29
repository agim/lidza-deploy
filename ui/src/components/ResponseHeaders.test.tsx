import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import { ResponseHeaders } from './ResponseHeaders';

const api = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn() }));
vi.mock('../lib/api', () => api);
vi.mock('./ToastProvider', () => ({ useToast: () => () => {} }));

afterEach(() => { cleanup(); vi.clearAllMocks(); });

const allowed = ['Content-Security-Policy', 'Referrer-Policy', 'Strict-Transport-Security', 'X-Content-Type-Options', 'X-Frame-Options'];
const view = (headers: Record<string, string>) => ({ headers, allowed, supported: true, applied: 'caddy', hostnames: ['shop.example.com'] });

it('adds the recommended security headers, edits one and saves the set', async () => {
  api.get.mockResolvedValue(view({}));
  api.put.mockImplementation(async (_path: string, body: { headers: Record<string, string> }) => view(body.headers));
  render(<ResponseHeaders appID="shop" />);
  expect(await screen.findByText('No response headers are set.')).toBeInTheDocument();
  expect(screen.getByRole('button', { name: 'Save response headers' })).toBeDisabled();
  fireEvent.click(screen.getByRole('button', { name: 'Add the recommended security headers' }));
  fireEvent.change(screen.getByRole('textbox', { name: 'X-Frame-Options' }), { target: { value: 'DENY' } });
  fireEvent.click(screen.getByRole('button', { name: 'Remove Referrer-Policy' }));
  fireEvent.click(screen.getByRole('button', { name: 'Save response headers' }));
  await waitFor(() => expect(api.put).toHaveBeenCalledWith('control/native-apps/shop/response-headers', { headers: { 'Strict-Transport-Security': 'max-age=31536000', 'X-Content-Type-Options': 'nosniff', 'X-Frame-Options': 'DENY' } }));
  // Saved: nothing left to save, and the removed header can be added again.
  await waitFor(() => expect(screen.getByRole('button', { name: 'Save response headers' })).toBeDisabled());
  expect(screen.getByRole('option', { name: 'Referrer-Policy' })).toBeInTheDocument();
});

it('warns about an enforcing Content-Security-Policy and shows the server refusal', async () => {
  api.get.mockResolvedValue(view({ 'Content-Security-Policy': "default-src 'self'" }));
  api.put.mockRejectedValue(new Error('the web server did not accept the response headers; nothing changed'));
  render(<ResponseHeaders appID="shop" />);
  expect(await screen.findByRole('note')).toHaveTextContent('Content-Security-Policy-Report-Only');
  fireEvent.change(screen.getByRole('textbox', { name: 'Content-Security-Policy' }), { target: { value: "default-src 'none'" } });
  fireEvent.click(screen.getByRole('button', { name: 'Save response headers' }));
  expect(await screen.findByText(/nothing changed/)).toBeInTheDocument();
});

it('says why the setting is not available', async () => {
  api.get.mockResolvedValue({ headers: {}, allowed, supported: false, reason: "this server's web server is not one the agent can add response headers to", hostnames: ['shop.example.com'] });
  render(<ResponseHeaders appID="shop" />);
  expect(await screen.findByText(/Not available for this application/)).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Save response headers' })).not.toBeInTheDocument();
});

it('shows the setting as not available when the server answers without it', async () => {
  // An older agent, or any answer that is not the setting's.
  api.get.mockResolvedValue({ status: 'ok' });
  render(<ResponseHeaders appID="shop" />);
  expect(await screen.findByText(/does not offer the setting yet/)).toBeInTheDocument();
  api.get.mockResolvedValue(undefined);
  cleanup();
  render(<ResponseHeaders appID="shop" />);
  expect(await screen.findByText(/does not offer the setting yet/)).toBeInTheDocument();
});
