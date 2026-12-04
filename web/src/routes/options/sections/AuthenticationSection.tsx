import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, ApiError } from '../../../api/client'
import { useOptionsState } from '../../../api/hooks'
import { useToastStore } from '../../../store/toasts'
import { useUIStore } from '../../../store/ui'
import { Toggle } from '../../../components/Toggle'
import { SectionCard, Field, SaveButton, inputCls } from '../common'
import { buildDeovrPayload } from './deovrPayload'

// Authentication: player credentials (DeoVR/HereSphere) + MCP access token
// + dedicated transcoder bearer (independent of UI auth).
export function AuthenticationSection() {
  const { data: state } = useOptionsState()
  const queryClient = useQueryClient()
  const toast = useToastStore.getState()
  const askConfirm = useUIStore((s) => s.askConfirm)

  const [authEnabled, setAuthEnabled] = useState(false)
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [showToken, setShowToken] = useState(false)
  const [showTranscoderToken, setShowTranscoderToken] = useState(false)

  useEffect(() => {
    const d = state?.config?.interfaces?.deovr
    if (d) {
      setAuthEnabled(d.auth_enabled)
      setUsername(d.username)
      setPassword(d.password) // redacted sentinel "***" when set
    }
  }, [state?.config?.interfaces?.deovr])

  // 404 when UI auth is disabled (no UI creds → no token can exist)
  const { data: tokenData, error } = useQuery({
    queryKey: ['mcpToken'],
    queryFn: () => api.get<{ token: string }>('/options/mcp-token', { toastOnError: false }),
    retry: false
  })
  const mcpUnavailable = error instanceof ApiError && error.status === 404

  const { data: transcoderToken } = useQuery({
    queryKey: ['transcoderToken'],
    queryFn: () => api.get<{ token: string }>('/options/transcoder-token')
  })

  const regenerate = useMutation({
    mutationFn: () => api.post<{ token: string }>('/options/transcoder-token/regenerate', {}),
    onSuccess: () => {
      toast.success('Transcoder token regenerated — update remote workers')
      queryClient.invalidateQueries({ queryKey: ['transcoderToken'] })
    }
  })

  const save = useMutation({
    mutationFn: () =>
      api.put(
        '/options/interface/deovr',
        buildDeovrPayload(state!.config, { auth_enabled: authEnabled, username, password })
      ),
    onSuccess: () => {
      toast.success('Authentication settings saved')
      queryClient.invalidateQueries({ queryKey: ['optionsState'] })
    }
  })

  return (
    <div className="space-y-4">
      <SectionCard title="Player credentials">
        <p className="mb-3 text-sm text-muted">
          Used by DeoVR/HereSphere players. A successful player login also unlocks this web UI in the headset
          browser (via a session cookie).
        </p>
        <div className="max-w-md space-y-3">
          <Toggle checked={authEnabled} onChange={setAuthEnabled} label="Authentication enabled" />
          <Field label="Username">
            <input value={username} onChange={(e) => setUsername(e.target.value)} className={inputCls} autoComplete="off" />
          </Field>
          <Field label="Password" hint="Shown as *** when a password is set — enter a new one to change it">
            <input
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              className={inputCls}
              autoComplete="new-password"
            />
          </Field>
          <SaveButton onClick={() => save.mutate()} pending={save.isPending} />
        </div>
      </SectionCard>

      <SectionCard title="MCP access">
        {mcpUnavailable ? (
          <p className="text-sm text-muted">
            MCP is disabled. Set the <code className="font-mono">UI_USERNAME</code> and{' '}
            <code className="font-mono">UI_PASSWORD</code> environment variables to enable the MCP endpoint and UI
            authentication.
          </p>
        ) : (
          <>
            <p className="mb-3 text-sm text-muted">
              Bearer token for the MCP endpoint (<code className="font-mono">/mcp</code>). Derived from the UI
              credentials — it changes when they change.
            </p>
            <div className="flex max-w-xl items-center gap-2">
              <input
                readOnly
                type={showToken ? 'text' : 'password'}
                value={tokenData?.token ?? ''}
                className={`${inputCls} font-mono text-xs`}
              />
              <button onClick={() => setShowToken((s) => !s)} className="rounded-lg border border-line px-3 py-1.5 text-sm">
                {showToken ? 'Hide' : 'Reveal'}
              </button>
              <button
                onClick={() => {
                  navigator.clipboard.writeText(tokenData?.token ?? '')
                  toast.success('Token copied')
                }}
                className="rounded-lg border border-line px-3 py-1.5 text-sm"
              >
                Copy
              </button>
            </div>
          </>
        )}
      </SectionCard>

      <SectionCard title="Transcoder access">
        <p className="mb-3 text-sm text-muted">
          Dedicated bearer token for <code className="font-mono">xbvr-transcoder</code> (independent of UI auth).
          Set <code className="font-mono">XBVR_TRANSCODER_TOKEN</code> to this value and{' '}
          <code className="font-mono">XBVR_URL</code> to this server. If the transcoder mounts a library folder
          somewhere else, add{' '}
          <code className="font-mono">-directory &lt;dir on xbvr&gt;=&lt;dir on transcoder&gt;</code> for each one.
          Generating a new token invalidates existing workers until they are updated.
        </p>
        <div className="flex max-w-xl flex-wrap items-center gap-2">
          <input
            readOnly
            type={showTranscoderToken ? 'text' : 'password'}
            value={transcoderToken?.token ?? ''}
            className={`${inputCls} min-w-0 flex-1 font-mono text-xs`}
          />
          <button
            onClick={() => setShowTranscoderToken((s) => !s)}
            className="rounded-lg border border-line px-3 py-1.5 text-sm"
          >
            {showTranscoderToken ? 'Hide' : 'Reveal'}
          </button>
          <button
            onClick={() => {
              navigator.clipboard.writeText(transcoderToken?.token ?? '')
              toast.success('Token copied')
            }}
            className="rounded-lg border border-line px-3 py-1.5 text-sm"
          >
            Copy
          </button>
          <button
            disabled={regenerate.isPending}
            onClick={async () => {
              if (
                await askConfirm({
                  title: 'Generate a new transcoder token?',
                  message:
                    'Existing remote workers will stop authenticating until they use the new token. The local auto-launched transcoder is restarted automatically.',
                  danger: true
                })
              ) {
                regenerate.mutate()
              }
            }}
            className="rounded-lg border border-line px-3 py-1.5 text-sm"
          >
            Generate new
          </button>
        </div>
      </SectionCard>
    </div>
  )
}
