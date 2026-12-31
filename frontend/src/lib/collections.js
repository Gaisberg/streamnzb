// crypto.randomUUID only exists on https and localhost, and most installs are
// reached over plain http on the LAN.
export const newCollectionID = () => `c${Date.now().toString(36)}${Math.random().toString(36).slice(2, 8)}`

// forkCollections gives a duplicated metadata profile's collections ids of
// their own. Jellyfin clients fetch artwork by an id derived from this one,
// often without saying for which stream, so two profiles must not share it.
export function forkCollections(profile) {
  if (!profile.collections?.length) return profile
  return { ...profile, collections: profile.collections.map((collection) => ({ ...collection, id: newCollectionID() })) }
}
