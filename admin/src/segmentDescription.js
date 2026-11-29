const knownSegments = new Set(['character-owners', 'guest-players', 'recent-players']);

export function segmentDescription(t, segment) {
  return knownSegments.has(segment.id) ? t('segment.description.' + segment.id) : segment.description;
}
