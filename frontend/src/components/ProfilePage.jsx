import React, { useState, useEffect } from 'react'
import { PageIntro, SettingsColumn } from "@/components/ui/page"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { PasswordInput } from "@/components/ui/password-input"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { AlertCircle, AlertTriangle, Loader2, LogOut, Save } from "lucide-react"
import { ThemeSwatch } from "@/components/AccountMenu"
import { BASE_MODES, COMMUNITY_LINKS } from "@/components/accountOptions"
import { THEME_PRESETS } from "@/lib/themes"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"

function EnvOverrideIndicator({ show, message = 'Overwritten by environment variable on restart.' }) {
  if (!show) return null
  return (
    <TooltipProvider delayDuration={100}>
      <Tooltip>
        <TooltipTrigger asChild>
          <button type="button" className="inline-flex items-center text-warning hover:text-warning align-middle" aria-label={message}>
            <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
          </button>
        </TooltipTrigger>
        <TooltipContent side="top" align="start">{message}</TooltipContent>
      </Tooltip>
    </TooltipProvider>
  )
}

export const ProfilePage = React.memo(function ProfilePage({
  currentUser,
  hasAccount = true,
  version,
  config,
  sendCommand,
  theme,
  onThemeChange,
  onLogout,
  onUsernameChanged,
  onPasswordChanged,
}) {
  const envOverrides = config?.env_overrides ?? []
  const currentUsername = config?.admin_username || currentUser || 'admin'

  const [username, setUsername] = useState(currentUsername)
  const [usernameSaving, setUsernameSaving] = useState(false)
  const [usernameMessage, setUsernameMessage] = useState({ type: '', text: '' })

  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [passwordError, setPasswordError] = useState('')
  const [passwordSaved, setPasswordSaved] = useState(false)
  const [passwordLoading, setPasswordLoading] = useState(false)

  useEffect(() => {
    setUsername(config?.admin_username || currentUser || 'admin')
  }, [config?.admin_username, currentUser])

  const handleSaveUsername = async (e) => {
    e.preventDefault()
    setUsernameMessage({ type: '', text: '' })
    const trimmed = (username || '').trim()
    if (!trimmed) {
      setUsernameMessage({ type: 'error', text: 'Username cannot be empty.' })
      return
    }
    if (trimmed === (config?.admin_username || 'admin')) {
      setUsernameMessage({ type: '', text: 'No change.' })
      return
    }
    if (!sendCommand) {
      setUsernameMessage({ type: 'error', text: 'Not connected.' })
      return
    }
    setUsernameSaving(true)
    try {
      await sendCommand('save_config', { admin_username: trimmed })
      setUsernameMessage({ type: 'success', text: 'Username saved. Use it to log in next time.' })
      onUsernameChanged?.(trimmed)
    } catch (error) {
      setUsernameMessage({ type: 'error', text: error.message || 'Save failed.' })
    } finally {
      setUsernameSaving(false)
    }
  }

  const handleChangePassword = async (e) => {
    e.preventDefault()
    setPasswordError('')
    setPasswordSaved(false)

    if (newPassword !== confirmPassword) {
      setPasswordError('New passwords do not match')
      return
    }
    if (newPassword.length < 6) {
      setPasswordError('Password must be at least 6 characters long')
      return
    }
    if (!sendCommand) {
      setPasswordError('Not connected. Please wait...')
      return
    }

    setPasswordLoading(true)
    try {
      // The server checks the current password and answers 403 with the
      // reason when it is wrong.
      await sendCommand('update_password', { username: currentUser, password: newPassword, currentPassword })
      setCurrentPassword('')
      setNewPassword('')
      setConfirmPassword('')
      setPasswordSaved(true)
      onPasswordChanged?.()
    } catch (err) {
      setPasswordError(err.message || 'Failed to connect to server')
    } finally {
      setPasswordLoading(false)
    }
  }

  const usernameDisabled = envOverrides.includes('admin_username')

  return (
    <SettingsColumn>
      <PageIntro>
        {hasAccount ? 'Your dashboard login, how the dashboard looks, and your session.' : 'How the dashboard looks.'}
      </PageIntro>

      {hasAccount && (
        <>
          <form onSubmit={handleSaveUsername}>
            <Card>
              <CardHeader>
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0 flex-1 max-w-120 space-y-0.5">
                    <CardTitle>Account</CardTitle>
                    <CardDescription>Manage the username you use to sign in to the dashboard.</CardDescription>
                  </div>
                  <Button
                    type="submit"
                    variant="destructive"
                    size="icon"
                    disabled={usernameSaving || usernameDisabled}
                    aria-label={usernameSaving ? 'Saving username' : 'Save username'}
                  >
                    {usernameSaving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
                  </Button>
                </div>
              </CardHeader>
              <CardContent className="space-y-3">
                <div className="rounded-md border border-border/60">
                  <div className="p-3">
                    <div className="flex flex-col gap-3 xl:flex-row xl:items-center xl:gap-4">
                      <div className="min-w-0 xl:flex-1">
                        <Label htmlFor="profile-username" className="text-sm font-medium flex items-center gap-1.5">Username <EnvOverrideIndicator show={envOverrides.includes('admin_username')} /></Label>
                      </div>
                      <div className="w-full xl:max-w-xs">
                        <Input
                          id="profile-username"
                          value={username}
                          onChange={(e) => setUsername(e.target.value)}
                          placeholder="admin"
                          disabled={usernameSaving || usernameDisabled}
                          className="h-9 w-full"
                        />
                      </div>
                    </div>
                    <p className="mt-3 text-sm text-muted-foreground">
                      The username you use to log in. Save to apply.
                    </p>
                  </div>
                </div>
                {usernameMessage.text && (
                  <div className={cn(
                    "rounded-md border px-3 py-2 text-sm",
                    usernameMessage.type === 'error'
                      ? 'border-destructive/30 bg-destructive/10 text-destructive'
                      : 'border-border bg-muted/30 text-muted-foreground'
                  )}>
                    {usernameMessage.text}
                  </div>
                )}
              </CardContent>
            </Card>
          </form>

          <form onSubmit={handleChangePassword}>
            <Card>
              <CardHeader>
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0 flex-1 max-w-120 space-y-0.5">
                    <CardTitle>Password</CardTitle>
                    <CardDescription>Change your password. You will stay logged in after changing it.</CardDescription>
                  </div>
                  <Button
                    type="submit"
                    variant="destructive"
                    size="icon"
                    disabled={passwordLoading}
                    aria-label={passwordLoading ? 'Saving password' : 'Save password'}
                  >
                    {passwordLoading ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
                  </Button>
                </div>
              </CardHeader>
              <CardContent className="space-y-3">
                <div className="rounded-md border border-border/60">
                  <div className="p-3">
                    <div className="flex flex-col gap-3 xl:flex-row xl:items-center xl:gap-4">
                      <div className="min-w-0 xl:flex-1">
                        <Label htmlFor="profile-current-password" className="text-sm font-medium">Current password</Label>
                      </div>
                      <div className="w-full xl:max-w-sm">
                        <PasswordInput
                          id="profile-current-password"
                          placeholder="Enter current password"
                          value={currentPassword}
                          onChange={(e) => setCurrentPassword(e.target.value)}
                          disabled={passwordLoading}
                          className="h-9 w-full"
                        />
                      </div>
                    </div>
                  </div>
                  <div className="relative p-3">
                    <div className="absolute left-3 right-3 top-0 border-t border-border/60" />
                    <div className="flex flex-col gap-3 xl:flex-row xl:items-center xl:gap-4">
                      <div className="min-w-0 xl:flex-1">
                        <Label htmlFor="profile-new-password" className="text-sm font-medium">New password</Label>
                      </div>
                      <div className="w-full xl:max-w-sm">
                        <PasswordInput
                          id="profile-new-password"
                          placeholder="Min 6 characters"
                          value={newPassword}
                          onChange={(e) => setNewPassword(e.target.value)}
                          disabled={passwordLoading}
                          className="h-9 w-full"
                        />
                      </div>
                    </div>
                  </div>
                  <div className="relative p-3">
                    <div className="absolute left-3 right-3 top-0 border-t border-border/60" />
                    <div className="flex flex-col gap-3 xl:flex-row xl:items-center xl:gap-4">
                      <div className="min-w-0 xl:flex-1">
                        <Label htmlFor="profile-confirm-password" className="text-sm font-medium">Confirm new password</Label>
                      </div>
                      <div className="w-full xl:max-w-sm">
                        <PasswordInput
                          id="profile-confirm-password"
                          placeholder="Confirm new password"
                          value={confirmPassword}
                          onChange={(e) => setConfirmPassword(e.target.value)}
                          disabled={passwordLoading}
                          className="h-9 w-full"
                        />
                      </div>
                    </div>
                  </div>
                </div>
                {passwordError && (
                  <div className="flex items-center gap-2 rounded-md border border-destructive/30 bg-destructive/10 p-3 text-sm text-destructive">
                    <AlertCircle className="h-4 w-4 shrink-0" />
                    <span>{passwordError}</span>
                  </div>
                )}
                {passwordSaved && !passwordError && (
                  <p role="status" className="text-sm text-success">Password changed.</p>
                )}
              </CardContent>
            </Card>
          </form>
        </>
      )}

      <AppearanceCard theme={theme} onThemeChange={onThemeChange} />
      <AboutCard version={version} onLogout={hasAccount ? onLogout : undefined} />
    </SettingsColumn>
  )
})

// ThemeOption is one choice in the Appearance card. It mirrors the radio items
// in the account menu, which phones don't get.
function ThemeOption({ selected, onSelect, children }) {
  return (
    <button
      type="button"
      role="radio"
      aria-checked={selected}
      onClick={onSelect}
      className={cn(
        "flex h-9 items-center gap-2 rounded-md border px-3 text-sm transition-colors",
        selected ? "border-primary bg-accent text-foreground" : "border-input text-muted-foreground hover:bg-accent hover:text-foreground"
      )}
    >
      {children}
    </button>
  )
}

function AppearanceCard({ theme, onThemeChange }) {
  if (!onThemeChange) return null
  return (
    <Card>
      <CardHeader>
        <CardTitle>Appearance</CardTitle>
        <CardDescription>Saved in this browser.</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div role="radiogroup" aria-label="Mode" className="grid grid-cols-3 gap-2">
          {BASE_MODES.map((mode) => (
            <ThemeOption key={mode.id} selected={theme === mode.id} onSelect={() => onThemeChange(mode.id)}>
              <mode.icon className="size-4 shrink-0" />
              {mode.label}
            </ThemeOption>
          ))}
        </div>
        <div className="space-y-2">
          <p className="eyebrow">Presets</p>
          <div role="radiogroup" aria-label="Preset" className="grid grid-cols-2 gap-2 sm:grid-cols-4">
            {THEME_PRESETS.map((preset) => (
              <ThemeOption key={preset.id} selected={theme === preset.id} onSelect={() => onThemeChange(preset.id)}>
                <ThemeSwatch colors={preset.swatch} className="mr-0" />
                {preset.label}
              </ThemeOption>
            ))}
          </div>
        </div>
      </CardContent>
    </Card>
  )
}

function AboutCard({ version, onLogout }) {
  return (
    <Card>
      <CardHeader>
        <CardTitle>StreamNZB</CardTitle>
        {version && <CardDescription className="tabular-nums">v{version}</CardDescription>}
      </CardHeader>
      <CardContent className="flex flex-wrap gap-2">
        {COMMUNITY_LINKS.map((link) => (
          <Button key={link.id} asChild variant="outline">
            <a href={link.href} target="_blank" rel="noopener noreferrer">
              <link.icon className="size-4" />
              {link.label}
            </a>
          </Button>
        ))}
        {onLogout && (
          <Button type="button" variant="outline" className="sm:ml-auto" onClick={onLogout}>
            <LogOut className="size-4" />
            Log out
          </Button>
        )}
      </CardContent>
    </Card>
  )
}
