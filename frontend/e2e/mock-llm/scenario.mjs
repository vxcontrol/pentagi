// Deterministic transcript for one "say hello" flow. Rules are matched (first
// hit wins) against the JSON of the whole request — tool definitions live in
// `tools`, not `messages`, so markers may come from either.
export const RULES = [
    {
        content: 'debian:stable-slim',
        label: 'image-chooser',
        match: /Docker Image Selector/,
    },
    {
        content: 'English',
        label: 'language-chooser',
        match: /Language Detector/,
    },
    {
        content: 'Say Hello Flow',
        label: 'flow-title',
        match: /Flow Title Generator/,
    },
    {
        content: 'Say hello to the user',
        label: 'task-title',
        match: /Task Title Generator/,
    },
    // The pattern detector must FAIL cleanly (plain text, no tool call): the
    // backend then derives the tool-call-ID template from the sampled ids —
    // this rule must sit above get_number since detector prompts quote samples.
    {
        content: 'call_000000',
        label: 'toolcall-pattern-detector',
        match: /submit_pattern/,
    },
    {
        label: 'toolcall-id-sample',
        match: /get_number/,
        toolCalls: [{ args: { value: 1 }, name: 'get_number' }],
    },
    {
        label: 'task-report',
        match: /report_result|TASK EXECUTION EVALUATOR AND REPORTER/,
        toolCalls: [
            {
                args: {
                    message: 'Task finished successfully',
                    result: 'Hello from the e2e mock LLM!',
                    success: true,
                },
                name: 'report_result',
            },
        ],
    },
    // The task e2e/specs/real/flow-stop-between-subtasks.spec.ts stops between its two subtasks. The
    // refinement after each one is held long enough to press Stop during it, and the agent says in its
    // result whether the operator's message reached its chain.
    {
        delayMs: 30_000,
        label: 'two-steps-refine-held',
        match: /^(?=[\s\S]*subtask_patch)(?=[\s\S]*E2E_TWO_STEPS)/,
        toolCalls: [{ args: { operations: [] }, name: 'subtask_patch' }],
    },
    {
        label: 'two-steps-plan',
        match: /^(?=[\s\S]*subtask_list)(?=[\s\S]*E2E_TWO_STEPS)/,
        toolCalls: [
            {
                args: {
                    message: 'Plan ready',
                    subtasks: [
                        { description: 'Check the sandbox kernel E2E_TWO_STEPS', title: 'First step' },
                        { description: 'Check the sandbox kernel again E2E_TWO_STEPS', title: 'Second step' },
                    ],
                },
                name: 'subtask_list',
            },
        ],
    },
    // The task e2e/specs/real/flow-restart.spec.ts restarts the backend during its creation, so its
    // plan is held past the restart. The next task's request quotes this one: its own rule sits above.
    {
        content: 'The plan of a task the restart cut off',
        delayMs: 60_000,
        label: 'restart-held-plan',
        match: /^(?=[\s\S]*subtask_list)(?=[\s\S]*E2E_RESTART_DURING_PLAN)/,
    },
    {
        label: 'two-steps-agent-read-the-message',
        match: /^(?=[\s\S]*"name":"done")(?=[\s\S]*E2E_TWO_STEPS)(?=[\s\S]*Also print the date)/,
        toolCalls: [
            {
                args: { message: 'Step done', result: 'Read the message of the operator', success: true },
                name: 'done',
            },
        ],
    },
    {
        label: 'two-steps-agent-done',
        match: /^(?=[\s\S]*"name":"done")(?=[\s\S]*E2E_TWO_STEPS)/,
        toolCalls: [{ args: { message: 'Step done', result: 'Step done', success: true }, name: 'done' }],
    },
    // An empty operations list means "plan unchanged".
    {
        label: 'subtask-refine',
        match: /subtask_patch/,
        toolCalls: [{ args: { operations: [] }, name: 'subtask_patch' }],
    },
    {
        label: 'subtask-plan',
        match: /subtask_list/,
        toolCalls: [
            {
                args: {
                    message: 'Plan ready',
                    subtasks: [{ description: 'Say hello to the user', title: 'Greet' }],
                },
                name: 'subtask_list',
            },
        ],
    },
    // The transcript's one real sandbox exec — the only Tier-2 leg that
    // exercises exec → terminal-log → WS streaming into the UI. The primary
    // agent has no terminal tool (only delegate tools like `pentester`), so
    // the chain is: primary delegates → the subagent (whose toolset has
    // `terminal` + its `hack_result` barrier) runs the command → reports with
    // the marker → the marker in each caller's transcript settles it. Order
    // matters: each rule below fires only after the ones above stopped
    // matching that agent's turn.
    {
        label: 'subagent-terminal-report',
        match: /^(?=[\s\S]*"hack_result")(?=[\s\S]*E2E_TERMINAL_OK)/,
        toolCalls: [
            {
                args: {
                    message: 'Terminal check passed, greeting delivered',
                    result: 'Terminal check E2E_TERMINAL_OK passed; greeted the user: Hello from the e2e mock LLM!',
                },
                name: 'hack_result',
            },
        ],
    },
    {
        // The assistant chain has no `done` barrier: answering it the way an agent is answered
        // feeds back a tool it cannot call, and the backend aborts on "tool 'done' repeated".
        content: 'Hello from the e2e mock LLM!',
        label: 'assistant-terminal-answer',
        match: /submit_flow_input[\s\S]*E2E_TERMINAL_OK|E2E_TERMINAL_OK[\s\S]*submit_flow_input/,
    },
    {
        label: 'agent-terminal-done',
        match: /E2E_TERMINAL_OK/,
        toolCalls: [
            {
                args: {
                    message: 'Greeted the user',
                    result: 'Hello from the e2e mock LLM!',
                    success: true,
                },
                name: 'done',
            },
        ],
    },
    {
        label: 'agent-terminal',
        match: /"terminal"/,
        toolCalls: [
            {
                args: {
                    cwd: '/',
                    detach: false,
                    input: 'uname -a && echo E2E_TERMINAL_OK',
                    message: 'Checking the sandbox kernel',
                    timeout: 0,
                },
                name: 'terminal',
            },
        ],
    },
    {
        label: 'agent-delegate',
        match: /"pentester"/,
        toolCalls: [
            {
                args: {
                    message: 'Delegating the greeting task',
                    question: 'Say hello to the user from the sandbox.',
                },
                name: 'pentester',
            },
        ],
    },
];

// Any agent turn not matched above settles its subtask via the `done` barrier
// tool — plain text answers would loop through the reflector instead.
export const FALLBACK = {
    label: 'agent-done',
    toolCalls: [
        {
            args: {
                message: 'Greeted the user',
                result: 'Hello from the e2e mock LLM!',
                success: true,
            },
            name: 'done',
        },
    ],
};
