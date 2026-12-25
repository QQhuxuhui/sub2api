export default {
  iqProbe: {
    nav: 'IQ Monitor',
    title: 'IQ Monitor',
    description: 'Scheduled quizzes and drawings per group and account, to catch weaker or swapped models',
    minutes: '{n} min',
    tabs: {
      overview: 'Overview',
      monitors: 'Monitors',
      sets: 'Question sets',
      runs: 'Runs'
    },
    scope: { group: 'Groups', account: 'Accounts' },
    health: { good: 'Normal', low: 'Low', bad: 'Abnormal', idle: 'Not run yet' },
    overview: { noMatch: 'No group matches', stopped: 'Stopped', private: 'Not public', answers: 'Answers' },
    route: { label: 'Route', unknown: 'Route unknown', pending: 'Looking up route', noRule: 'no rule hit found' },
    monitors: {
      add: 'Monitor accounts',
      needSet: 'Create a question set first',
      empty: 'No monitors yet. Create a question set, then pick accounts and a model from a group.',
      runNow: 'Run now',
      runStarted: 'Started; the list refreshes when it finishes',
      confirmDelete: 'Delete monitor "{name}" and all its runs?'
    },
    columns: {
      account: 'Account',
      model: 'Model',
      set: 'Set',
      score: 'Latest score',
      trend: 'Last 24h',
      lastRun: 'Last run',
      interval: 'Interval',
      alert: 'Alert',
      enabled: 'Enabled'
    },
    alertState: {
      off: 'Off',
      ok: 'OK',
      low: 'Low score',
      invalid: 'Invalid'
    },
    status: {
      never: 'Never run',
      running: 'Running',
      scored: 'Scored',
      invalid: 'Invalid',
      skipped: 'Skipped'
    },
    actions: {
      saved: 'Saved',
      deleted: 'Deleted'
    },
    monitorDialog: {
      createTitle: 'Add monitor',
      editTitle: 'Edit monitor',
      account: 'Account',
      group: 'Group',
      pickGroup: 'Pick a group',
      accounts: 'Accounts ({n} selected)',
      selectAll: 'Select all',
      selectNone: 'Select none',
      noAccounts: 'No accounts in this group',
      model: 'Model',
      modelPlaceholder: 'e.g. gpt-5.5',
      modelHint: 'The model name clients request; it goes through the account model mapping. Suggestions come from the first selected account.',
      set: 'Question set',
      pickSet: 'Pick a set',
      interval: 'Interval (minutes)',
      intervalHint: 'At least 10 minutes; runs drift by ±10%',
      effort: 'Reasoning effort',
      effortDefault: 'Not sent (upstream default)',
      effortHint: 'Leave empty to measure what clients get by default',
      maxTokens: 'Max output tokens',
      maxTokensHint: '0 = path default; ignored for Codex OAuth accounts',
      enabled: 'Enabled',
      alert: 'Alerts',
      alertHint: 'Mailed to the alert recipients under Ops → Email notifications. Each state alerts once; a recovery mail is sent when the score is back above the threshold.',
      threshold: 'Score threshold (%)',
      lowRounds: 'Consecutive low rounds',
      invalidRounds: 'Consecutive invalid rounds',
      created: 'Created {created} monitors; {skipped} accounts already had the same monitor'
    },
    sets: {
      title: 'Question sets',
      add: 'New',
      empty: 'No question sets yet',
      counts: '{questions} questions ({enabled} enabled) · {monitors} monitors',
      enabledCount: '{n} enabled',
      import: 'Import JSON',
      builtin: 'Built-in',
      export: 'Export JSON',
      noDescription: 'No description',
      inUse: 'Monitors use this set; delete or change them first',
      createTitle: 'New question set',
      editTitle: 'Edit question set',
      name: 'Name',
      description: 'Description',
      confirmDelete: 'Delete set "{name}" and all its questions?',
      importInvalid: 'The file is not valid JSON',
      imported: 'Imported "{name}" with {n} questions'
    },
    questions: {
      add: 'Add question',
      empty: 'This set has no questions',
      title: 'Title',
      prompt: 'Prompt',
      promptHint: 'Sent as the user message. The "答案：xxx" output instruction is appended automatically.',
      system: 'System prompt (optional)',
      expected: 'Expected answer',
      expectedHint: "Separate accepted alternatives with {'||'}, e.g. 42{'||'}forty-two",
      judge: 'Judge',
      weight: 'Weight',
      tolerance: 'Tolerance',
      sortOrder: 'Order',
      enabled: 'Enabled',
      note: 'Note',
      notePlaceholder: 'Source, what it separates, etc.',
      createTitle: 'Add question',
      editTitle: 'Edit question',
      confirmDelete: 'Delete question "{name}"? Past runs keep their copy.',
      hint: 'Only the line after the last "答案：" is judged. Exact ignores case, spacing and surrounding quotes; choice reads the leading option letters (order-free for multi-select); numeric takes the first number and compares within the tolerance.'
    },
    judge: {
      exact: 'Exact',
      choice: 'Choice letters',
      numeric: 'Numeric'
    },
    verdict: {
      correct: 'Correct',
      wrong: 'Wrong',
      format_error: 'Format error',
      error: 'Request failed',
      unsupported: 'Unsupported path'
    },
    detail: {
      title: '{name} / {model}',
      trend: 'Last {n} rounds',
      noRuns: 'No runs yet',
      round: 'Round',
      manual: 'manual',
      cost: 'Est. cost',
      legend: '✓ correct  ✗ wrong  ? format error  ! request failed  – unsupported. Click a cell for the raw reply. Cost is estimated at catalog prices and never charged.',
      expected: 'Expected',
      extracted: 'Extracted',
      upstreamModel: 'Sent upstream',
      responseModel: 'Upstream reported',
      latency: 'Latency',
      firstToken: 'first token',
      tokens: 'Input / output tokens',
      reasoning: 'reasoning',
      emptyReply: '(empty reply)'
    },
    runs: {
      allStatus: 'All statuses',
      allMonitors: 'All monitors',
      time: 'Time',
      breakdown: 'Right / wrong / format / failed',
      breakdownValue: '{c} / {w} / {f} / {e}',
      message: 'Note',
      empty: 'No runs',
      clickHint: 'Click to see every answer of this round'
    },
    runDialog: {
      title: 'Round result: {name} / {model}',
      reply: 'Raw reply',
      loadFailed: 'The answers could not be loaded',
      empty: { running: 'This round is still running', skipped: 'This round was skipped, nothing was asked', expired: 'Answers are kept for {n} days and have been removed', none: 'No answers' }
    },
    errors: {
      IQ_PROBE_SET_BUILTIN: 'The built-in question set cannot be deleted',
      IQ_PROBE_SET_NOT_FOUND: 'Question set not found',
      IQ_PROBE_QUESTION_NOT_FOUND: 'Question not found',
      IQ_PROBE_MONITOR_NOT_FOUND: 'Monitor not found',
      IQ_PROBE_SET_IN_USE: 'Monitors use this set; delete or change them first',
      IQ_PROBE_MONITOR_DUPLICATE: 'This account already has a monitor for the same model and set',
      IQ_PROBE_MONITOR_BUSY: 'This monitor is already running'
    }
  }
}
