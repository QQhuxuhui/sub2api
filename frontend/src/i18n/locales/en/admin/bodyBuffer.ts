export default {
  bodyBuffer: {
    title: 'Buffer Monitor',
    status: {
      ok: 'Healthy',
      tight: 'Memory tight',
      rejecting: 'Rejecting requests',
      unknown: 'No data',
      off: 'Not recording'
    },
    ranges: { '1h': '1 hour', '6h': '6 hours', '24h': '24 hours', '7d': '7 days' },
    allGroups: 'All groups',
    rejected: { title: 'Rejected requests', of: 'of', none: 'No requests were rejected in this period' },
    memory: { title: 'Buffer memory', used: 'Used', limit: 'Limit' },
    groups: {
      title: 'Affected groups',
      none: 'No group was rejected',
      group: 'Group',
      requests: 'Requests',
      rejected: 'Rejected',
      share: 'Share',
      unknown: 'Unknown group'
    },
    spill: {
      title: 'Disk spill',
      status: {
        unavailable: 'Unavailable',
        off: 'Off',
        nogroup: 'No group selected',
        tripped: 'Stopped: too many faults',
        slow: 'Paused: slow disk',
        active: 'Spilling',
        standby: 'Standby'
      },
      saved: 'Memory saved',
      requests: 'requests',
      reset: 'Resume',
      addGroup: 'Add group'
    },
    more: {
      title: 'More metrics',
      record: 'Record statistics',
      stopTitle: 'Stop recording?',
      stopMessage: 'This page will stop receiving new data.'
    },
    charts: { memory: 'Memory detail', reject: 'Reject rate by size', wait: 'Upstream wait', retry: 'Retry success', spill: 'Spill activity' },
    series: {
      budget: 'Buffer',
      heap: 'Go heap',
      container: 'Container',
      le1m: '≤1MB',
      le5m: '1–5MB',
      gt5m: '>5MB',
      p50: 'P50',
      p90: 'P90',
      released: 'Spilled',
      readbacks: 'Read back',
      faults: 'Faults'
    },
    badges: { global: 'Global', http: 'HTTP', samples: 'Samples', missing: 'Missing', unknownSize: 'Unknown size' },
    empty: 'No data',
    incomplete: 'Incomplete'
  }
}
