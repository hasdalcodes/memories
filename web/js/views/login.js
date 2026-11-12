import { api } from '../api.js';

// Renders a combined log-in / register form into el; calls onDone(user) on success.
export function renderLogin(el, onDone) {
  const card = document.createElement('form');
  card.className = 'card';
  card.innerHTML = `
    <h1>Sign in to memories</h1>
    <label for="email">Email</label>
    <input id="email" name="email" type="email" autocomplete="username" required>
    <label for="password">Password</label>
    <input id="password" name="password" type="password" autocomplete="current-password" minlength="10" required>
    <div class="row">
      <button class="primary" type="submit" data-action="login">Log in</button>
      <button type="submit" data-action="register">Create account</button>
    </div>
    <div class="error" role="alert"></div>`;
  const err = card.querySelector('.error');

  card.addEventListener('submit', async (ev) => {
    ev.preventDefault();
    err.textContent = '';
    const body = { email: card.email.value, password: card.password.value };
    try {
      if (ev.submitter?.dataset.action === 'register') {
        await api('/auth/register', { method: 'POST', body });
      }
      onDone(await api('/auth/login', { method: 'POST', body }));
    } catch (e) {
      err.textContent = e.message;
    }
  });
  el.append(card);
}
