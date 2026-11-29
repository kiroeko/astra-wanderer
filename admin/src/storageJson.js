export function formatStorageJSON(text) {
  if (typeof JSON.rawJSON !== 'function') return text;
  return JSON.stringify(JSON.parse(text, (_key, value, context) =>
    typeof value === 'number' ? JSON.rawJSON(context.source) : value), null, 2);
}
