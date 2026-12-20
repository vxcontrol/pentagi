import { execFileSync, spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { devNull, tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, describe, expect, it } from 'vitest';

const SCRIPTS = join(__dirname, '..', '..', 'scripts');
const env = { ...process.env, GIT_CONFIG_GLOBAL: devNull, GIT_CONFIG_NOSYSTEM: '1' };

let repo = '';

const git = (...args: string[]) =>
    execFileSync('git', ['-C', repo, '-c', 'user.email=e2e@example.com', '-c', 'user.name=e2e', ...args], {
        encoding: 'utf8',
        env,
    }).trim();

const commit = (name: string) => {
    writeFileSync(join(repo, 'file'), name);
    git('add', '-A');
    git('commit', '-m', name);

    return git('rev-parse', 'HEAD');
};

type History = { a: string; b: string; c: string };

// v2.1.0 and v2.2.0 behind a third commit, the tip of the branch on the remote.
const history = (branch: string): History => {
    repo = mkdtempSync(join(tmpdir(), 'docker-tags-'));
    git('init', '-q', '-b', branch);
    const a = commit('a');
    git('tag', 'v2.1.0');
    const b = commit('b');
    git('tag', 'v2.2.0');
    const c = commit('c');
    git('update-ref', `refs/remotes/origin/${branch}`, c);

    return { a, b, c };
};

const assignments = (stdout: string) =>
    Object.fromEntries(
        stdout
            .split('\n')
            .filter(Boolean)
            .map((line) => {
                const at = line.indexOf('=');

                return [line.slice(0, at), line.slice(at + 1).replace(/^'(.*)'$/, '$1')];
            }),
    );

const plan = (args: string[]) => {
    const { status, stderr, stdout } = spawnSync('sh', [join(SCRIPTS, 'docker-tags.sh'), ...args], {
        cwd: repo,
        encoding: 'utf8',
        env,
    });

    return { answer: assignments(stdout), status, stderr };
};

// A local build sources version.sh with PENTAGI_RELEASE_TAG unset, as build-image.sh does.
const localStamp = (edition: string) => {
    const localEnv: NodeJS.ProcessEnv = { ...env, PENTAGI_EDITION: edition };
    delete localEnv.PENTAGI_RELEASE_TAG;
    const source = `. "${join(SCRIPTS, 'version.sh')}" > /dev/null`;
    const { status, stdout } = spawnSync(
        'sh',
        ['-c', `${source}; printf 'version=%s\\nrevision=%s\\n' "$PACKAGE_VER" "$PACKAGE_REV"`],
        { cwd: repo, encoding: 'utf8', env: localEnv },
    );

    return { answer: assignments(stdout), status };
};

const short = (sha: string) => sha.slice(0, 7);

type Row = {
    arrange: (h: History) => string[];
    branch?: 'main' | 'master';
    name: string;
    refusal?: string;
    want: (h: History) => 'refused' | Record<string, string>;
};

const rows: Row[] = [
    {
        arrange: () => ['ce', 'branch', 'main'],
        name: 'a main push at the tip moves latest and latest-ce, stamped as a build after the last release',
        want: ({ c }) => ({
            kind: 'latest',
            label: `2.2.0-ce.h${short(c)}`,
            moving_tags: 'latest latest-ce',
            release_tags: '',
            revision: short(c),
            version: '2.2.0',
        }),
    },
    {
        arrange: ({ c }) => {
            git('tag', 'v2.3.0', c);

            return ['ce', 'tag', 'v2.3.0'];
        },
        name: 'a release tag at the tip of main is stamped with its own version and moves latest with its line tags',
        want: () => ({
            kind: 'release',
            label: '2.3.0-ce',
            moving_tags: 'latest latest-ce',
            release_tags: '2.3.0-ce 2.3-ce 2-ce',
            revision: '',
            version: '2.3.0',
        }),
    },
    {
        arrange: ({ c }) => {
            git('tag', 'v2.3.0', c);

            return ['ce', 'branch', 'main'];
        },
        name: 'the main run of a commit a release tag marks stamps no release and leaves latest to the tag run',
        want: ({ c }) => ({
            kind: 'latest',
            label: `2.3.0-ce.h${short(c)}`,
            moving_tags: '',
            release_tags: '',
            revision: short(c),
        }),
    },
    {
        arrange: ({ c }) => {
            git('tag', 'v2.3.0', c);
            git('update-ref', 'refs/remotes/origin/main', commit('d'));

            return ['ce', 'tag', 'v2.3.0'];
        },
        name: 'a release tag behind the tip of main keeps its own tags and leaves latest',
        want: () => ({ label: '2.3.0-ce', moving_tags: '', release_tags: '2.3.0-ce 2.3-ce 2-ce' }),
    },
    {
        arrange: ({ b, c }) => {
            git('tag', 'v2.3.0', c);
            git('checkout', '-q', b);
            commit('e');
            git('tag', 'v2.2.1');

            return ['ce', 'tag', 'v2.2.1'];
        },
        name: 'a hotfix on an older line moves its own line, not the major tag and not latest',
        want: () => ({ label: '2.2.1-ce', moving_tags: '', release_tags: '2.2.1-ce 2.2-ce' }),
    },
    {
        arrange: ({ b }) => {
            git('checkout', '-q', b);
            commit('e');
            git('tag', 'v2.3.0');
            git('checkout', '-q', 'main');
            git('tag', 'v2.2.1');

            return ['ce', 'tag', 'v2.2.1'];
        },
        name: 'a lower release tag at the tip of main leaves latest to the main run',
        want: () => ({ label: '2.2.1-ce', moving_tags: '', release_tags: '2.2.1-ce 2.2-ce' }),
    },
    {
        arrange: ({ b }) => {
            git('checkout', '-q', b);
            commit('e');
            git('tag', 'v2.3.0');
            git('checkout', '-q', 'main');
            git('tag', 'v2.2.1');

            return ['ce', 'branch', 'main'];
        },
        name: 'the main run of a commit a lower release tag marks moves latest and latest-ce',
        want: ({ c }) => ({
            kind: 'latest',
            label: `2.2.1-ce.h${short(c)}`,
            moving_tags: 'latest latest-ce',
            release_tags: '',
        }),
    },
    {
        arrange: ({ c }) => {
            git('update-ref', 'refs/remotes/origin/main', commit('d'));
            git('checkout', '-q', c);

            return ['ce', 'branch', 'main'];
        },
        name: 'a re-run of a main run the branch has moved past leaves latest',
        want: ({ c }) => ({ kind: 'latest', label: `2.2.0-ce.h${short(c)}`, moving_tags: '' }),
    },
    {
        arrange: () => {
            git('checkout', '-q', '-b', 'feature/x');

            return ['ce', 'branch', 'feature/x'];
        },
        name: 'a branch other than main publishes nothing',
        want: () => ({ kind: 'none', moving_tags: '', release_tags: '' }),
    },
    { arrange: () => ['ce', 'tag', 'v2.3.0-rc1'], name: 'a tag that is not vX.Y.Z is refused', want: () => 'refused' },
    {
        arrange: ({ c }) => {
            git('tag', 'v3.0.0', c);

            return ['ee', 'tag', 'v3.0.0'];
        },
        branch: 'master',
        name: 'an Enterprise release tag at the tip of master is stamped X.Y.Z-ee and moves latest-ee with its line tags',
        want: () => ({
            kind: 'release',
            label: '3.0.0-ee',
            moving_tags: 'latest-ee',
            release_tags: '3.0.0-ee 3.0-ee 3-ee',
            revision: '',
            version: '3.0.0',
        }),
    },
    {
        arrange: () => {
            commit('d');
            git('tag', 'v3.0.0');
            git('update-ref', 'refs/remotes/origin/master', commit('e'));

            return ['ee', 'branch', 'master'];
        },
        branch: 'master',
        name: 'master after a release takes its number from that release tag',
        want: () => ({
            kind: 'latest',
            label: `3.0.0-ee.h${short(git('rev-parse', 'HEAD'))}`,
            moving_tags: 'latest-ee',
            version: '3.0.0',
        }),
    },
    {
        arrange: () => ['ee', 'branch', 'master'],
        branch: 'master',
        name: 'master before its first release takes its number from the nearest tag',
        want: ({ c }) => ({ label: `2.2.0-ee.h${short(c)}`, moving_tags: 'latest-ee', version: '2.2.0' }),
    },
    {
        arrange: ({ c }) => {
            git('tag', 'v3.0.0-ee', c);

            return ['ee', 'tag', 'v3.0.0-ee'];
        },
        branch: 'master',
        name: 'a tag with an edition suffix is not a release tag',
        want: () => 'refused',
    },
];

afterEach(() => rmSync(repo, { force: true, recursive: true }));

describe('docker-tags.sh', () => {
    it.each(rows)('$name', ({ arrange, branch = 'main', refusal = 'is not a release tag', want }) => {
        const h = history(branch);
        const { answer, status, stderr } = plan(arrange(h));
        const expected = want(h);

        if (expected === 'refused') {
            expect(status).toBe(1);
            expect(stderr).toContain(refusal);
            expect(answer).toEqual({});

            return;
        }

        expect(status).toBe(0);
        expect(answer).toMatchObject(expected);
    });
});

describe('version.sh, sourced by a local build', () => {
    it('stamps a checkout of a tagged commit as that release', () => {
        history('main');
        git('checkout', '-q', 'v2.2.0');

        expect(localStamp('ce')).toEqual({ answer: { revision: '', version: '2.2.0' }, status: 0 });
    });

    it('stamps a commit after the tag with its revision', () => {
        const { c } = history('main');

        expect(localStamp('ce')).toEqual({ answer: { revision: short(c), version: '2.2.0' }, status: 0 });
    });
});
