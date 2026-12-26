const _cfg = (window as Window & { __MEMELO_CONFIG__?: { baseUrl?: string } }).__MEMELO_CONFIG__
const BASE = _cfg?.baseUrl ? _cfg.baseUrl.replace(/\/$/, '') + '/' : ''

/** Thrown when a call needs a logged-in user and there is none (HTTP 401). */
export class LoginRequiredError extends Error {
  constructor() {
    super('login required')
    this.name = 'LoginRequiredError'
  }
}

/** The error of a failed call: LoginRequiredError for a 401, else what failed. */
function failure(res: Response, what: string): Error {
  if (res.status === 401) return new LoginRequiredError()
  return new Error(`${what} failed: ${res.status}`)
}

/** The server's message of a failed call, e.g. why a signup was refused. */
async function messageOf(res: Response): Promise<string | null> {
  const body = await res.json().catch(() => null) as { message?: string } | null
  return body?.message ?? null
}

export interface User {
  user_id: string
  username: string
}

/** The logged-in user, or null for an anonymous visitor. */
export async function me(): Promise<User | null> {
  const res = await fetch(`${BASE}api/auth/me`)
  if (!res.ok) throw failure(res, 'get user')
  const body: { user: User | null } = await res.json()
  return body.user
}

async function credentialsCall(path: string, username: string, password: string, what: string): Promise<User> {
  const res = await fetch(`${BASE}api/auth/${path}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username, password }),
  })
  if (!res.ok) {
    // 400, 401 and 409 say what was wrong, fit to show the user.
    const message = res.status < 500 ? await messageOf(res) : null
    throw new Error(message ?? `${what} failed: ${res.status}`)
  }
  return res.json()
}

/** Logs a user in; the server keeps the login in an HttpOnly cookie. */
export function login(username: string, password: string): Promise<User> {
  return credentialsCall('login', username, password, 'login')
}

/** Creates a user with an account of their own and logs them in. */
export function signup(username: string, password: string): Promise<User> {
  return credentialsCall('signup', username, password, 'signup')
}

export async function logout(): Promise<void> {
  const res = await fetch(`${BASE}api/auth/logout`, { method: 'POST' })
  if (!res.ok) throw failure(res, 'logout')
}

export interface Meme {
  id: string
  caption: string
  type: string
  ocr_result: string
  on_screen_text: string
  audio_transcript: string
  audio_track: string
  thumbnail_url: string
  thumbnail_w: number
  thumbnail_h: number
  original_url: string
  original_w: number
  original_h: number
  sorting_id: number
  status: string
  edited: boolean
  tags?: string[]
  // tags_edited: the tags were edited by hand; automatic tagging keeps them.
  tags_edited?: boolean
  // editable: the meme is the logged-in user's own; they may change and delete it.
  editable: boolean
}

export interface Tag {
  name: string
  description: string
}

// listTags is the tag vocabulary: the only tags a meme can be given by hand.
export async function listTags(): Promise<Tag[]> {
  const res = await fetch(`${BASE}api/tags`)
  if (!res.ok) throw new Error(`list tags failed: ${res.status}`)
  const body: { tags: Tag[] } = await res.json()
  return body.tags ?? []
}

// Pagination is where the next page starts; the cursor is opaque.
export interface Pagination {
  searcher: string
  cursor: string
}

export interface SearchResponse {
  memes: Meme[]
  next_page: Pagination | null
}

// searchMemes finds memes matching the query that have all the tags.
export async function searchMemes(
  query: string,
  tags: string[],
  page: Pagination | null,
  limit = 20,
  signal?: AbortSignal,
): Promise<SearchResponse> {
  const params = new URLSearchParams({ q: query, limit: String(limit) })
  tags.forEach(t => params.append('tag', t))
  if (page) {
    params.set('after_searcher', page.searcher)
    params.set('after_cursor', page.cursor)
  }
  const res = await fetch(`${BASE}api/memes?${params}`, { signal })
  if (!res.ok) throw new Error(`search failed: ${res.status}`)
  return res.json()
}

export interface UploadUrlResponse {
  upload_url: string
  form_fields: Record<string, string>
  token: string
}

export async function getUploadUrl(
  mime: string,
  length: number,
): Promise<UploadUrlResponse> {
  const res = await fetch(`${BASE}api/memes/get-upload-url`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ mime, length }),
  })
  if (!res.ok) throw failure(res, 'get upload url')
  return res.json()
}

export function uploadToS3Post(
  url: string,
  formFields: Record<string, string>,
  file: File,
  onProgress?: (pct: number) => void,
): Promise<void> {
  return new Promise((resolve, reject) => {
    const form = new FormData()
    for (const [key, value] of Object.entries(formFields)) {
      form.append(key, value)
    }
    form.append('file', file)

    const xhr = new XMLHttpRequest()
    xhr.upload.onprogress = e => {
      if (e.lengthComputable && onProgress) onProgress(Math.round((e.loaded / e.total) * 100))
    }
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        resolve()
      } else {
        reject(new Error(`S3 upload failed: ${xhr.status}`))
      }
    }
    xhr.onerror = () => reject(new Error('network error'))
    xhr.open('POST', url)
    xhr.send(form)
  })
}

export interface JobSubmitted {
  job_id: string
}

export type JobStatus = 'new' | 'storing' | 'done' | 'failed'

/** A meme job: creating a meme or replacing a meme's media from an upload, or recomputing a meme. */
export interface Job {
  id: string
  type: 'create_meme' | 'update_media' | 'recompute'
  status: JobStatus
  done: boolean
  failed: boolean
  duplicate: boolean
  error?: string
  meme_id?: string
  /** The meme once the job is done. */
  meme?: Meme
}

async function submitJob(url: string, token: string, what: string): Promise<JobSubmitted> {
  const res = await fetch(url, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ token }),
  })
  if (!res.ok) throw failure(res, what)
  return res.json()
}

/** Starts a job that creates a meme from an upload; follow it with waitForJob. */
export function parseByToken(token: string): Promise<JobSubmitted> {
  return submitJob(`${BASE}api/memes/parse-by-token`, token, 'parse by token')
}

export async function getJob(id: string): Promise<Job> {
  const res = await fetch(`${BASE}api/jobs/${id}`)
  if (!res.ok) throw failure(res, 'get job')
  return res.json()
}

const JOB_POLL_MS = 1000
const JOB_TIMEOUT_MS = 10 * 60 * 1000

/**
 * Polls a job until it is done or failed and returns it; onStatus sees each
 * status it passes. Throws if it takes longer than the timeout.
 */
export async function waitForJob(id: string, onStatus?: (status: JobStatus) => void): Promise<Job> {
  const deadline = Date.now() + JOB_TIMEOUT_MS
  for (;;) {
    let job: Job | null = null
    try {
      job = await getJob(id)
    } catch (e) {
      // A dropped poll is retried until the timeout; a lost login is not.
      if (e instanceof LoginRequiredError || Date.now() > deadline) throw e
    }
    if (job) {
      onStatus?.(job.status)
      if (job.done || job.failed) return job
    }
    if (Date.now() > deadline) throw new Error('timed out waiting for the meme')
    await new Promise(r => setTimeout(r, JOB_POLL_MS))
  }
}

export async function getMeme(id: string): Promise<Meme | null> {
  const res = await fetch(`${BASE}api/memes/${id}`)
  if (res.status === 404) return null
  if (!res.ok) throw new Error(`get meme failed: ${res.status}`)
  return res.json()
}

export async function updateMeme(
  id: string,
  fields: { caption?: string; on_screen_text?: string; audio_transcript?: string; audio_track?: string; tags?: string[] },
): Promise<Meme> {
  const res = await fetch(`${BASE}api/memes/${id}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(fields),
  })
  if (!res.ok) {
    if (res.status === 401) throw new LoginRequiredError()
    // A 400 names what was wrong, e.g. a tag that is not in the vocabulary.
    const message = res.status === 400 ? await messageOf(res) : null
    throw new Error(message ?? `update meme failed: ${res.status}`)
  }
  return res.json()
}

export async function deleteMeme(id: string): Promise<void> {
  const res = await fetch(`${BASE}api/memes/${id}`, { method: 'DELETE' })
  if (!res.ok) throw failure(res, 'delete meme')
}

/**
 * Recomputes a meme and waits for it. Resolves with the recomputed meme, or
 * with null when it turned out a duplicate of another meme and was deleted.
 */
export async function recomputeMeme(id: string): Promise<Meme | null> {
  const res = await fetch(`${BASE}api/memes/${id}/recompute`, { method: 'POST' })
  if (!res.ok) throw failure(res, 'recompute meme')
  const submitted: JobSubmitted = await res.json()
  const job = await waitForJob(submitted.job_id)
  if (job.failed) throw new Error(`recompute meme failed: ${job.error ?? 'unknown error'}`)
  if (job.duplicate) return null
  const meme = job.meme ?? (await getMeme(id))
  if (!meme) throw new Error('recompute meme failed: the meme is gone')
  return meme
}

/** Starts a job that replaces a meme's original or thumbnail; follow it with waitForJob. */
export function updateMemeMedia(
  id: string,
  token: string,
  field: 'original' | 'thumbnail',
): Promise<JobSubmitted> {
  return submitJob(`${BASE}api/memes/${id}/update-media/${field}`, token, 'update meme media')
}
