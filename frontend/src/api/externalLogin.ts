/**
 * External system login ticket API.
 * Issues a one-time signed ticket bound to the caller-provided nonce; the
 * backend returns the target URL with the ticket in the fragment.
 */

import { apiClient } from './client'

export interface ExternalLoginTicketResponse {
  redirect_url: string
}

/** Error reason returned (HTTP 404) when the backend has external login disabled. */
export const EXTERNAL_LOGIN_DISABLED_REASON = 'EXTERNAL_LOGIN_DISABLED'

export async function issueExternalLoginTicket(nonce: string): Promise<ExternalLoginTicketResponse> {
  const { data } = await apiClient.post<ExternalLoginTicketResponse>('/user/external-login/ticket', { nonce })
  return data
}

export const externalLoginAPI = {
  issueExternalLoginTicket,
}

export default externalLoginAPI
