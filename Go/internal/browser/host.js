// Runs in the tab's isolated world. The page can use its own DOM but never
// receives a reference to the other accounts' targets or control channels.
(async () => {
  if (window !== window.top) throw new Error('GG_FRAME');
  // Edge can finish loading a new tab before it has attached the view.
  // Give the first real layout a chance to arrive, without requiring focus.
  if (!window.innerWidth || !window.innerHeight) {
    await new Promise((resolve) => {
      const finish = () => {
        clearTimeout(deadline);
        window.removeEventListener('resize', ready);
        resolve();
      };
      const ready = () => {
        if (window.innerWidth && window.innerHeight) finish();
      };
      const deadline = setTimeout(finish, 1500);
      window.addEventListener('resize', ready);
      ready();
    });
  }
  const { port1, port2 } = new MessageChannel();
  const pending = new Map();
  let seq = 0;
  let timer;
  try {
    await new Promise((resolve, reject) => {
      timer = setTimeout(() => reject(new Error('GG_CONNECT')), 8000);
      port1.onmessage = ({ data }) => {
        if (data.ready) return resolve();
        const req = pending.get(data.id);
        if (!req) return;
        pending.delete(data.id);
        if (data.error) req.reject(new Error(data.error));
        else req.resolve(data.value);
      };
      window.postMessage('connect', location.origin, [port2]);
    });
  } finally {
    clearTimeout(timer);
  }
  window.invokeSlot = (type, payload) =>
    new Promise((resolve, reject) => {
      const id = ++seq;
      pending.set(id, { resolve, reject });
      port1.postMessage({ id, type, payload });
    });
  window.signSlot = async (payload) => {
    const proof = await window.invokeSlot('sign', payload);
    // Read only layout and readiness, after the callback. A frame detaching
    // during inspection must not discard a completed signing operation.
    try {
      const doc = document;
      const field = doc.getElementById('gg-prompt-input');
      const child = doc.querySelector('iframe[src*="/app/_/bscframe"]')?.contentDocument;
      return {
        proof,
        layout: {
          top: window === window.top,
          webDriver: navigator.webdriver,
          width: window.innerWidth,
          height: window.innerHeight,
          editor: field?.clientWidth || 0,
          child: !child ? 0 : (child.readyState === 'complete' && child.URL !== 'about:blank' ? 2 : 1),
        },
      };
    } catch {
      return { proof };
    }
  };
  return true;
})();
