export default {
  anthropicFailover: {
    title: 'Failover Rules',
    description: 'Switch accounts by rule when an upstream fails, without penalising the account.',
    saved: 'Saved',
    failed: 'Operation failed',
    statsWindow: 'Last {days} days',
    platforms: {
      aria: 'Platform',
      anthropic: 'Anthropic',
      openai: 'OpenAI',
      cacheFill: 'Cache fill',
      sessionMerge: 'Session merge',
      stickyMagnet: 'Priority magnet',
      openaiStickyMagnet: 'OpenAI priority return'
    },
    groups: {
      title: 'Enabled groups',
      empty: 'No Anthropic groups',
      emptyOpenai: 'No OpenAI groups'
    },
    limits: {
      maxRuleSwitches: 'Max switches per request',
      maxRuleSwitchesHint: 'How many account switches rules may trigger in one request (1–10)'
    },
    rules: {
      title: 'Rules',
      hint: 'Top to bottom, first match wins. Only upstream HTTP 4xx that would be returned to the customer; 401/403/429 and 5xx already switch accounts.',
      add: 'Add rule',
      empty: 'No rules yet',
      enabled: 'On',
      name: 'Name',
      status: 'Status',
      statusHint: 'Empty = any 4xx; 401/403/429 are not allowed',
      anyStatus: 'Any 4xx',
      keywords: 'Keywords',
      keywordsPlaceholder: 'One per line, e.g. no available channel',
      keywordRequired: 'Every rule needs at least one keyword',
      statusOrKeywordRequired: 'Each rule needs a status code or at least one keyword',
      action: 'Action',
      actionHint: '"Return" only stops matching in this table; the error is handled as before',
      actionFailover: 'Switch account',
      actionReturn: 'Return',
      hits: 'Hits',
      recovery: 'Recovery',
      moveUp: 'Move up',
      moveDown: 'Move down'
    },
    streamRetry: {
      title: 'In-stream failure retry',
      hint: 'When an upstream answers 200 and then fails before any output with one of these error codes, the request is retried: pool-mode accounts on the same account first, then on another account. The account is not penalised. Applies to every group. Empty turns it off.',
      off: 'Off',
      placeholder: 'Error code, Enter to add',
      invalid: 'Error codes may only contain a-z, 0-9, _ . - (up to 64 characters)'
    },
    stream: {
      title: 'In-stream error switches',
      hint: 'When an upstream fails in-stream after sending only heartbeats, the account is switched automatically, without the rule table'
    },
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
    },
    openaiStickyMagnet: {
      title: 'OpenAI priority return',
      hint: 'Moves a session bound to a lower priority account back to a higher priority (lower number) account that has room and few recent failures, at most once per cooldown. OpenAI groups on the legacy scheduler (advanced scheduler off) only; WebSocket and previous_response_id requests never move.',
      empty: 'No OpenAI groups'
    },
    stickyMagnet: {
      title: 'Priority magnet',
      hint: 'Keeps sessions on, and returns them to, higher priority (lower number) accounts: a failover does not rebind a still schedulable account; a session moves back when a higher priority account has room, at most once per cooldown. Anthropic groups, /v1/messages only.',
      modes: { off: 'Off', observe: 'Observe', apply: 'Apply' },
      mode: 'Mode',
      filters: 'Settings',
      userIds: 'User IDs',
      idsPlaceholder: 'Empty = whole group; comma or newline separated',
      cooldown: 'Cooldown (minutes)',
      threshold: 'Load threshold (%)',
      invalidIds: 'IDs must be positive integers',
      invalidNumber: 'Cooldown 1-240 minutes, threshold 1-100',
      empty: 'No Anthropic groups'
    },
    sessionMerge: {
      title: 'Session-less request merge',
      hint: 'Requests without a session (no metadata.user_id, a blank one or bare hex) are sent with a few stable Claude Code sessions so the upstream holds fewer session slots. Requests with a session, claude-cli or a session header are untouched. API Key accounts, no passthrough, /v1/messages only; after a failed injected attempt the request sends the original.',
      instanceHint: 'Counters are per process: instance · config id',
      pendingHint: 'Saved config id; this instance has not loaded it yet (about 30 s)',
      statsUnavailable: 'Statistics unavailable',
      groupsUnavailable: 'Group list unavailable; only configured groups are shown',
      inflight: 'In flight',
      modes: { off: 'Off', observe: 'Observe', apply: 'Apply' },
      mode: 'Mode',
      filters: 'Scope',
      userIds: 'User IDs',
      apiKeyIds: 'API key IDs',
      uaPrefixes: 'UA prefixes',
      idsPlaceholder: 'Empty for all; comma or newline separated',
      uaPlaceholder: 'One per line, e.g. ReactorNetty/; empty for all',
      windowMinutes: 'Window (min)',
      buckets: 'Buckets',
      invalidIds: 'Filters take positive integer IDs only',
      invalidPrefixes: 'UA prefixes cannot contain blank lines',
      empty: 'No Anthropic groups',
      stats: {
        window: 'Window',
        eligible: 'Eligible',
        skipped: 'Skipped',
        outbound: 'Outbound',
        applied: 'Rewritten',
        seeds: 'Sources',
        sessions: 'Sessions',
        failRate: 'Injection failures',
        okRate: 'Success (in flight)'
      }
    },
    recent: {
      title: 'Recent events',
      empty: 'No events',
      time: 'Time',
      reason: 'Reason',
      status: 'Status',
      group: 'Group',
      accounts: 'Accounts',
      result: 'Result',
      recovered: 'Recovered',
      failed: 'Failed',
      canceled: 'Client left'
    }
  }
}
