(() => {
  const form = document.querySelector('#compose');
  const field = document.querySelector('#prompt');
  const send = document.querySelector('#send');
  const status = document.querySelector('#compose-status');
  const recovery = document.querySelector('#check-turn');
  const limit = Number(form.dataset.maxBytes);
  let busy = false;
  const post = (url, fields) => fetch(url, {
    method: 'POST', body: new URLSearchParams(fields), cache: 'no-store',
    mode: 'same-origin', credentials: 'same-origin', redirect: 'error', referrerPolicy: 'same-origin',
  });
  const update = () => { send.disabled = busy || !field.value.trim(); };
  const release = (message) => {
    busy = false;
    field.disabled = false;
    status.textContent = message;
    update();
    field.focus();
  };
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    if (busy) return;
    const prompt = field.value;
    if (!prompt.trim() || new TextEncoder().encode(prompt).length > limit) {
      status.textContent = 'Enter a message within the size limit.';
      return;
    }
    const original = location.href;
    busy = true;
    field.disabled = true;
    update();
    status.textContent = 'Sending…';
    // The server mints the request ID; without one nothing can be sent.
    let id = '';
    try {
      const response = await post(form.dataset.offer, { csrf: form.dataset.csrf });
      const text = response.status === 200 ? await response.text() : '';
      if (/^[0-9a-f]{32}$/.test(text)) id = text;
    } catch {
      // No ID: nothing was sent.
    }
    if (!id) {
      release('Could not start sending. Nothing was sent.');
      return;
    }
    const turn = form.dataset.chat + '/turn/' + id;
    // Keep the exact recovery address before the only write that can reach the gateway.
    try {
      history.replaceState(null, '', turn);
    } catch {
      release('Could not set the recovery address. Nothing was sent.');
      return;
    }
    recovery.href = turn;
    recovery.hidden = false;
    try {
      const response = await post(turn + '/send', { csrf: form.dataset.csrf, prompt });
      if (response.status === 202) {
        location.replace(form.dataset.chat);
        return;
      }
      if ([400, 401, 403, 409, 413, 422].includes(response.status)) {
        // Preserve pre-POST recovery for a reload in flight, but undo it once refused.
        history.replaceState(null, '', original);
        recovery.hidden = true;
        const reason = await response.text().catch(() => '');
        release(`${reason.trim() || 'Submission refused.'} Nothing was sent.`);
        return;
      }
    } catch {
      // Without an acknowledgment, only the original turn can be checked.
    }
    status.textContent = 'Submission unconfirmed. Check this turn; do not resend.';
    status.parentElement.classList.add('warn');
    recovery.focus();
  });
  field.addEventListener('input', update);
  field.addEventListener('keydown', (event) => {
    if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
      event.preventDefault();
      form.requestSubmit();
    }
  });
  field.disabled = false;
  form.classList.add('ready');
  update();
})();
