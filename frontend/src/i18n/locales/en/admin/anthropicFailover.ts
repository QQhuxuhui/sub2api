export default {
  anthropicFailover: {
    saved: 'Saved',
    failed: 'Operation failed',
    cacheFill: {
      title: 'Cache breakpoint fill',
      hint: 'When neither messages nor the request top level carry cache_control, add one breakpoint on the last message; if the upstream rejects it, resend without it. API Key accounts, no passthrough, /v1/messages only.',
      modes: { off: 'Off', observe: 'Observe', apply: 'Apply' },
      group: 'Group',
      mode: 'Mode',
      filters: 'Filters',
      userIds: 'User IDs',
      apiKeyIds: 'API key IDs',
      idsPlaceholder: 'Empty for all; comma or newline separated',
      invalidIds: 'Filters take positive integer IDs only',
      empty: 'No Anthropic groups'
    }
  }
}
