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
export type Project = Schemas['Project'];
export type ProjectList = Schemas['ProjectList'];
export type CreateProjectRequest = Schemas['CreateProjectRequest'];
export type ProjectServer = Schemas['ProjectServer'];
export type GitCredential = Schemas['GitCredential'];
export type CreateGitCredentialRequest = Schemas['CreateGitCredentialRequest'];
export type Application = Schemas['Application'];
export type CreateApplicationRequest = Schemas['CreateApplicationRequest'];
export type UpdateApplicationRequest = Schemas['UpdateApplicationRequest'];
export type ApplicationAction = Schemas['ApplicationAction'];
export type Volume = Schemas['Volume'];
export type CreateVolumeRequest = Schemas['CreateVolumeRequest'];
export type EnvVar = Schemas['EnvVar'];
export type EnvVarList = Schemas['EnvVarList'];
export type UpdateEnvVarsRequest = Schemas['UpdateEnvVarsRequest'];
export type Domain = Schemas['Domain'];
export type Deployment = Schemas['Deployment'];
export type CreateDeploymentRequest = Schemas['CreateDeploymentRequest'];
export type DeploymentLogLine = Schemas['DeploymentLogLine'];
export type DeploymentLogPage = Schemas['DeploymentLogPage'];
