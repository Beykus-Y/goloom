export class ApiError extends Error {
  constructor(status, text, code) {
    super(text);
    this.status = status;
    this.code = code;
  }
}

export async function api(path, {method = 'GET', body, signal, stream = false, keepalive = false} = {}) {
  const headers = {Accept: stream ? 'text/event-stream' : 'application/json'};
  if (method !== 'GET') {
    headers['X-GoLoom'] = '1';
    if (!(body instanceof FormData)) {
      headers['Content-Type'] = 'application/json';
      body = JSON.stringify(body ?? {});
    }
  }
  const response = await fetch('/api' + path, {method, body, signal, headers, keepalive, credentials:'same-origin', cache:'no-store', redirect:'error'});
  if (!response.ok) {
    if (response.status === 401 && !path.startsWith('/auth/') && path !== '/me' && typeof window !== 'undefined') {
      window.dispatchEvent(new Event('goloom:session-expired'));
    }
    let details, code;
    try { ({error: details, code} = await response.json()); } catch { /* non-JSON proxy error */ }
    throw new ApiError(response.status, typeof details === 'string' ? details : `Ошибка запроса (${response.status})`,code);
  }
  if (response.status === 204) return null;
  if (stream) {
    if (!response.body || !response.headers.get('content-type')?.toLowerCase().startsWith('text/event-stream')) {
      throw new ApiError(response.status, 'Сервер не открыл поток ответа.');
    }
    return response.body;
  }
  if (!response.headers.get('content-type')?.toLowerCase().includes('application/json')) return null;
  return response.json();
}

export async function readEvents(stream, onEvent) {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let pending = '', type = 'message', data = [], payloadLength = 0;
  let completed = false;
  function line(text) {
    if (text === '') {
      if (data.length) {
        const payload = JSON.parse(data.join('\n'));
        if (type === 'done') completed = true;
        onEvent(type, payload);
      }
      type = 'message';
      data = [];
      payloadLength = 0;
      return;
    }
    if (text[0] === ':') return;
    const colon = text.indexOf(':');
    const field = colon < 0 ? text : text.slice(0, colon);
    let value = colon < 0 ? '' : text.slice(colon + 1);
    if (value.startsWith(' ')) value = value.slice(1);
    if (field === 'event') type = value;
    if (field === 'data') {
      payloadLength += value.length;
      if (payloadLength > 1_000_000) throw new Error('Данные события превышают допустимый размер.');
      data.push(value);
    }
  }
  function consume(chunk, final = false) {
    pending += chunk;
    let start = 0;
    for (let i = 0; i < pending.length; i++) {
      const c = pending[i];
      if (c !== '\r' && c !== '\n') continue;
      if (!final && c === '\r' && i === pending.length - 1) break;
      line(pending.slice(start, i));
      if (c === '\r' && pending[i + 1] === '\n') i++;
      start = i + 1;
    }
    pending = pending.slice(start);
    if (pending.length > 1_000_000) throw new Error('Данные потока превышают допустимый размер.');
  }
  try {
    while (!completed) {
      const {value, done} = await reader.read();
      consume(decoder.decode(value, {stream:!done}), done);
      if (done) break;
    }
    if (!completed) throw new Error('Поток ответа прервался до завершения.');
  } finally {
    try { await reader.cancel(); } catch { /* already closed or aborted */ }
    reader.releaseLock();
  }
}
