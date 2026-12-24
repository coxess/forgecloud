/**
 * Readable aliases for the generated schemas. Everything here derives from
 * api/openapi.yaml through `bun run gen:api`, so nothing is handwritten.
 */
import type { components } from './schema.gen';

type Schemas = components['schemas'];

export type User = Schemas['User'];
export type Server = Schemas['Server'];
export type ServerStatus = Schemas['ServerStatus'];
export type ServerMetrics = Schemas['ServerMetrics'];
export type ServerList = Schemas['ServerList'];
export type CreateServerRequest = Schemas['CreateServerRequest'];
export type CreateServerResponse = Schemas['CreateServerResponse'];
export type Enrollment = Schemas['Enrollment'];
export type Overview = Schemas['Overview'];
export type BootstrapRequest = Schemas['BootstrapRequest'];
export type LoginRequest = Schemas['LoginRequest'];
export type Problem = Schemas['Problem'];
export type FieldError = Schemas['FieldError'];
