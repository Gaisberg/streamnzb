import { useEffect, useState } from 'react'
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { AlertCircle, Loader2 } from "lucide-react"
import { apiFetch } from "@/api"

// The server redirects back with ?sso_error after a failed single sign-on. Why
// it failed is only in the server log.
const SSO_ERROR = 'Single sign-on failed. Try again or use your password.'

export default function Login({ onLogin, version, ssoUrl }) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState(() =>
    new URLSearchParams(window.location.search).has('sso_error') ? SSO_ERROR : '')
  const [loading, setLoading] = useState(false)

  // Dropped from the address bar so a reload or bookmark does not repeat it.
  useEffect(() => {
    const url = new URL(window.location.href)
    if (!url.searchParams.has('sso_error')) return
    url.searchParams.delete('sso_error')
    window.history.replaceState(null, '', url)
  }, [])

  const handleSubmit = async (e) => {
    e.preventDefault()
    setError('')
    setLoading(true)

    try {
      const data = await apiFetch('/api/login', {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
        },
        body: JSON.stringify({ username, password }),
        skipAuthNotify: true,
      })

      if (data.success) {
        // The session cookie the response set is the credential; nothing is
        // kept on this side.
        onLogin(data.user, data.must_change_password || false)
      } else {
        setError(data.error || 'Login failed')
      }
    } catch (err) {
      setError(err.message || 'Failed to connect to server')
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="min-h-screen flex flex-col items-center justify-center bg-background p-4">
      {version && (
        <p className="absolute top-4 left-1/2 -translate-x-1/2 text-sm text-muted-foreground">
          StreamNZB v{version}
        </p>
      )}
      <Card className="w-full max-w-md">
        <CardHeader className="space-y-1">
          <CardTitle className="text-2xl font-semibold">Login</CardTitle>
          <CardDescription>
            Enter your credentials to access StreamNZB
          </CardDescription>
        </CardHeader>
        <CardContent>
          <form onSubmit={handleSubmit} className="space-y-4">
            {error && (
              <div className="flex items-center gap-2 p-3 text-sm text-destructive bg-destructive/10 rounded-md">
                <AlertCircle className="h-4 w-4" />
                <span>{error}</span>
              </div>
            )}
            
            <div className="space-y-2">
              <Label htmlFor="username">Username</Label>
              <Input
                id="username"
                type="text"
                placeholder="Enter your username"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                required
                autoFocus
                disabled={loading}
              />
            </div>

            <div className="space-y-2">
              <Label htmlFor="password">Password</Label>
              <Input
                id="password"
                type="password"
                placeholder="Enter your password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                required
                disabled={loading}
              />
            </div>

            <Button type="submit" className="w-full" disabled={loading}>
              {loading ? (
                <>
                  <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                  Logging in...
                </>
              ) : (
                'Login'
              )}
            </Button>
          </form>
          {ssoUrl && (
            <Button asChild variant="outline" className="mt-4 w-full">
              <a href={ssoUrl}>Sign in with SSO</a>
            </Button>
          )}
        </CardContent>
      </Card>
    </div>
  )
}
