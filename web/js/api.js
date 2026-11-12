// Thin fetch wrapper for /api/v1.
export class ApiError extends Error {
  constructor(status, message, data) { super(message); this.status = status; this.data = data; }
}

export async function api(path, { method = 'GET', body } = {}) {
  const res = await fetch('/api/v1' + path, {
    method,
    credentials: 'same-origin',
    headers: body ? { 'Content-Type': 'application/json' } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (res.status === 401 && path !== '/me' && !path.startsWith('/auth/')) {
    location.reload(); // session expired: back to the login screen
  }
  if (!res.ok) throw new ApiError(res.status, data.error || res.statusText, data);
  return data;
}
