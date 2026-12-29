// @ts-check
// How numbers, times, errors and settings are worded.

/** @param {number | undefined} n */
export const kTokens = (n) => Math.floor((n || 0) / 1000) + 'k';
/** @param {number} c */
export const money = (c) => '$' + (c > 0 && c < 0.01 ? c.toFixed(4) : c.toFixed(2));
/** @param {number} s */
export const secs = (s) => (s < 90 ? Math.round(s) + 's' : s < 5400 ? Math.round(s / 60) + 'm' : (s / 3600).toFixed(1) + 'h');

/** @param {string | undefined} iso */
export function ago(iso) {
  const s = (Date.now() - new Date(iso || '').getTime()) / 1000;
  if (!(s >= 0)) return '';
  if (s < 90) return 'just now';
  if (s < 5400) return Math.round(s / 60) + ' min ago';
  if (s < 129600) return Math.round(s / 3600) + ' h ago';
  return Math.round(s / 86400) + ' d ago';
}

/** @param {any} err */
export function errText(err) {
  if (!err) return 'unknown error';
  let t = err.message || String(err);
  if (err.data && typeof err.data === 'object' && err.data.detail) t += '\n' + err.data.detail;
  // "Internal error" says nothing: what went wrong is beside it.
  if (t === 'Internal error' && err.data && typeof err.data.error === 'string') t = err.data.error;
  return t;
}

/** @typedef {{ id: string, currentValue?: any, options?: { value: string, name: string }[] }} Option */

/** @param {readonly Option[]} options @param {string} id */
export const option = (options, id) => options.find((o) => o.id === id);

/** The model's short name, with the effort when it is not the default. @param {readonly Option[]} options */
export function modelLabel(options) {
  const m = option(options, 'model');
  if (!m) return '';
  const val = (m.options || []).find((o) => o.value === m.currentValue);
  let name = val ? val.name.replace(/^[^:]*: /, '').replace(/^claude-/, '') : m.currentValue;
  const e = option(options, 'effort');
  if (e && e.currentValue && e.currentValue !== 'default') name += ' ' + e.currentValue;
  return name;
}

/** The last part of a directory's path. @param {string} cwd */
export const baseName = (cwd) => cwd.split('/').filter(Boolean).pop() || '';
