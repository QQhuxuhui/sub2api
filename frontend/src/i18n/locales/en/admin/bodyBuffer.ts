export default {
  bodyBuffer: {
    title: 'Request Body Buffer',
    toggle: 'Collect',
    ranges: { '1h': '1 hour', '6h': '6 hours', '24h': '24 hours', '7d': '7 days' },
    allGroups: 'All groups',
    tiles: { budget: 'Budget usage', heap: 'Go heap', container: 'Container memory', largeReject: 'Large rejected' },
    charts: { memory: 'Memory', reject: 'Reject rate', wait: 'Upstream wait', retry: 'Retry success' },
    series: {
      budget: 'Budget',
      heap: 'Go heap',
      container: 'Container',
      le1m: '≤1MB',
      le5m: '1–5MB',
      gt5m: '>5MB',
      p50: 'P50',
      p90: 'P90'
    },
    badges: { global: 'Global', http: 'HTTP', samples: 'Samples', missing: 'Missing', unknownSize: 'Unknown size' },
    empty: 'No data',
    incomplete: 'Incomplete'
  }
}
