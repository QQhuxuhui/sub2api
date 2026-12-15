export default {
  openaiCacheExit: {
    title: 'Exit cache simulation',
    hint: 'When on, the cache reads shown and billed for Responses requests come only from the request and the session gap, independent of the upstream account; the account, per-user, zero-upstream boost and switch smoothing simulations stop acting on them.',
    allGroups: 'All groups',
    groupsN: '{n} groups',
    expand: 'Settings',
    collapse: 'Collapse',
    longer: 'Longer',
    unknown: 'Unknown gap',
    unknownHint: 'Used for a new session, a gap over 24 hours, or a failed read',
    invalid: 'Gaps must increase and ratios be within 0–100',
    takenOver: 'Taken over by exit simulation',
    floor: 'Never below upstream',
    floorHint: 'Off: the simulated value stands, also below the upstream'
  }
}
