/**
 * Projects, applications, variables, domains and deployments for the mock API.
 * Deployments advance with time when read. There is no WebSocket, so the
 * dashboard exercises its REST fallback against this mock.
 */
import { randomUUID } from 'node:crypto';
import type { components } from '../src/lib/api/schema.gen.ts';

type Schemas = components['schemas'];
type Application = Schemas['Application'];
type Deployment = Schemas['Deployment'];
type User = Schemas['User'];

export type Fail = (status: number, code: string, detail: string) => Error;

const STEPS = ['queued', 'preparing', 'building', 'starting', 'verifying', 'routing', 'succeeded'] as const;
const STEP_MS = 3_000;

export function createPhase2Mock(fail: Fail, servers: () => Schemas['Server'][]) {
  const projects: Schemas['Project'][] = [];
  const grants = new Map<string, Set<string>>();
  const credentials = new Map<string, Schemas['GitCredential'][]>();
  const applications = new Map<string, Application>();
  const env = new Map<string, Schemas['EnvVar'][]>();
  const domains = new Map<string, Array<Schemas['Domain']>>();
  const deployments = new Map<string, Deployment>();

  const notFound = () => fail(404, 'not_found', 'It does not exist.');
  const page = <T>(items: T[]) => ({ items, next_cursor: null });

  function advance(deployment: Deployment): Deployment {
    const { status } = deployment;
    if (status === 'succeeded' || status === 'failed' || status === 'cancelled') return deployment;
    const step = Math.floor((Date.now() - Date.parse(deployment.created_at)) / STEP_MS);
    deployment.status = STEPS[Math.min(step, STEPS.length - 1)]!;
    if (deployment.status !== 'queued') deployment.started_at ??= new Date().toISOString();
    if (deployment.status === 'succeeded') {
      deployment.finished_at = new Date().toISOString();
      deployment.commit_sha = '4f2a9c1d8e7b6a5f4e3d2c1b0a9f8e7d6c5b4a39';
      deployment.can_roll_back_to = true;
      const application = applications.get(deployment.application_id);
      if (application) {
        application.active_deployment = deployment;
        application.status = 'running';
        application.pending_changes = false;
      }
    }
    return deployment;
  }

  function logs(deployment: Deployment, afterSeq: number): Schemas['DeploymentLogPage'] {
    const reached = deployment.status === 'cancelled' ? 0 : STEPS.indexOf(advance(deployment).status as never);
    const items = STEPS.slice(1, reached + 1)
      .map((phase, index) => ({
        seq: index + 1,
        stream: 'system' as const,
        phase,
        logged_at: new Date().toISOString(),
        content: `Deployment is ${phase}`,
      }))
      .filter((line) => line.seq > afterSeq);
    const complete = ['succeeded', 'failed', 'cancelled'].includes(deployment.status);
    return { items, next_after_seq: items.at(-1)?.seq ?? afterSeq, complete, truncated: false };
  }

  /** Returns undefined for paths outside Phase 2. */
  return function route(method: string, url: URL, user: User, body: Record<string, unknown>) {
    const path = url.pathname.replace(/^\/api\/v1/, '');
    const parts = path.split('/').filter(Boolean);
    const [root, id = '', child, childId = ''] = parts;
    const is = (verb: string, pattern: RegExp) => method === verb && pattern.test(path);
    const ok = (value: unknown, status = 200) => ({ status, body: value });
    const empty = (status = 204) => ({ status });

    if (root === 'projects') {
      if (is('GET', /^\/projects$/)) return ok(page(projects));
      if (is('POST', /^\/projects$/)) {
        if (projects.some((item) => item.slug === body.slug)) {
          throw fail(409, 'already_exists', 'This slug is taken.');
        }
        const project: Schemas['Project'] = {
          id: randomUUID(),
          name: String(body.name),
          slug: String(body.slug),
          role: 'owner',
          created_at: new Date().toISOString(),
        };
        projects.unshift(project);
        return ok(project, 201);
      }
      const project = projects.find((item) => item.id === id);
      if (!project) throw notFound();
      const granted = grants.get(id) ?? grants.set(id, new Set()).get(id)!;
      if (!child && method === 'GET') return ok(project);
      if (child === 'servers') {
        if (method === 'GET') return ok({ items: servers().filter((server) => granted.has(server.id)) });
        if (user.instance_role !== 'admin') throw fail(403, 'forbidden', 'Administrators only.');
        if (method === 'PUT') granted.add(childId);
        else granted.delete(childId);
        return empty();
      }
      if (child === 'git-credentials') {
        const list = credentials.get(id) ?? credentials.set(id, []).get(id)!;
        if (method === 'GET') return ok({ items: list });
        if (method === 'POST') {
          const credential = {
            id: randomUUID(),
            name: String(body.name),
            host: String(body.host),
            username: String(body.username),
            created_at: new Date().toISOString(),
          };
          list.push(credential);
          return ok(credential, 201);
        }
        credentials.set(id, list.filter((item) => item.id !== childId));
        return empty();
      }
      if (child === 'applications') {
        if (method === 'GET') return ok(page([...applications.values()].filter((item) => item.project_id === id)));
        const application: Application = {
          context_dir: '.',
          dockerfile_path: 'Dockerfile',
          git_credential_id: null,
          health_path: null,
          health_timeout_seconds: 60,
          memory_mb: 512,
          cpu_millis: 1000,
          ...(body as Schemas['CreateApplicationRequest']),
          id: randomUUID(),
          project_id: id,
          status: 'not_deployed',
          observed_at: null,
          active_deployment: null,
          pending_changes: false,
          last_action: null,
          rollout_strategy: 'start_first',
          created_at: new Date().toISOString(),
        };
        applications.set(application.id, application);
        return ok(application, 201);
      }
    }

    if (root === 'applications') {
      const application = applications.get(id);
      if (!application) throw notFound();
      if (!child) {
        if (method === 'PATCH') Object.assign(application, body, { pending_changes: true });
        if (method === 'DELETE') {
          applications.delete(id);
          return empty(202);
        }
        return ok(application);
      }
      if (child === 'env') {
        let items = env.get(id) ?? [];
        if (method === 'PATCH') {
          const update = body as Schemas['UpdateEnvVarsRequest'];
          const replaced = new Set([...(update.unset ?? []), ...(update.set ?? []).map((item) => item.key)]);
          items = items.filter((item) => !replaced.has(item.key));
          for (const item of update.set ?? []) {
            const secret = item.is_secret ?? true;
            items.push({
              key: item.key,
              is_secret: secret,
              available_at_build: item.available_at_build ?? false,
              value: secret ? null : item.value,
            });
          }
          env.set(id, items);
          application.pending_changes = true;
        }
        return ok({ items, pending_changes: application.pending_changes });
      }
      if (child === 'domains') {
        const list = domains.get(id) ?? domains.set(id, []).get(id)!;
        if (method === 'GET') return ok({ items: list });
        const domain: Schemas['Domain'] = {
          id: randomUUID(),
          hostname: String(body.hostname),
          status: 'pending_dns',
          expected_records: [{ type: 'A', value: '203.0.113.10' }],
          last_error: null,
        };
        list.push(domain);
        return ok(domain, 201);
      }
      if (child === 'deployments') {
        const history = [...deployments.values()].filter((item) => item.application_id === id);
        if (method === 'GET') return ok(page(history.map(advance).reverse()));
        if (history.map(advance).some((item) => !item.finished_at)) {
          throw fail(409, 'operation_in_progress', 'A deployment is already running.');
        }
        const request = body as Schemas['CreateDeploymentRequest'];
        const deployment: Deployment = {
          id: randomUUID(),
          application_id: id,
          number: history.length + 1,
          type: request.type,
          status: 'queued',
          git_branch: application.git_branch,
          commit_sha: null,
          source_deployment_id: request.source_deployment_id ?? null,
          error: null,
          can_roll_back_to: false,
          server_online: true,
          triggered_by: { id: user.id, display_name: user.display_name },
          created_at: new Date().toISOString(),
          started_at: null,
          finished_at: null,
        };
        deployments.set(deployment.id, deployment);
        return ok(deployment, 202);
      }
    }

    if (root === 'domains') {
      for (const list of domains.values()) {
        const index = list.findIndex((item) => item.id === id);
        if (index < 0) continue;
        if (method === 'DELETE') {
          list.splice(index, 1);
          return empty();
        }
        list[index]!.status = 'active';
        return ok(list[index]);
      }
      throw notFound();
    }

    if (root === 'deployments') {
      const deployment = deployments.get(id);
      if (!deployment) throw notFound();
      if (child === 'logs') return ok(logs(deployment, Number(url.searchParams.get('after_seq') ?? 0)));
      if (child === 'cancel') {
        const { status } = advance(deployment);
        if (status === 'routing' || deployment.finished_at) {
          throw fail(409, 'not_cancellable', 'It can no longer be cancelled.');
        }
        deployment.status = 'cancelled';
        deployment.finished_at = new Date().toISOString();
        return ok(deployment);
      }
      return ok(advance(deployment));
    }

    return undefined;
  };
}
