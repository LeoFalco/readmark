// Starts Sentry in the browser: errors, traces and session replay. layout.html loads it, after the
// SDK, only when Readmark has a DSN for the panel.
(function () {
  var cfg = document.currentScript.dataset;
  if (!window.Sentry) return; // the SDK was blocked, for example by an ad blocker
  Sentry.init({
    dsn: cfg.dsn,
    release: cfg.release || undefined,
    environment: 'production',
    integrations: [
      Sentry.browserTracingIntegration(),
      // Text is recorded as shown. What must never leave the page carries the class sentry-block
      // or sentry-mask in the templates (API key, QR code, pairing code, phone number), and form
      // fields are masked by default. No compression: its worker would need blob: in the CSP.
      Sentry.replayIntegration({ maskAllText: false, blockAllMedia: false, useCompression: false }),
    ],
    tracesSampleRate: 1,
    replaysSessionSampleRate: 0.1,
    replaysOnErrorSampleRate: 1,
  });
  if (cfg.tenant) Sentry.setUser({ id: cfg.tenant, email: cfg.email || undefined, username: cfg.name || undefined });
})();
