// @vitest-environment jsdom
import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { useForm } from 'react-hook-form'
import { Form } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { FormSettingRow, SettingsCard } from '@/components/ui/setting'

function Harness() {
  const form = useForm({ defaultValues: { proxy_host: '0.0.0.0' } })
  const refuse = () => form.setError('proxy_host', { type: 'server', message: '"a" is not an address of this machine' })
  return (
    <Form {...form}>
      <SettingsCard title="NNTP Proxy Server" description="Lets other apps use StreamNZB." actions={<span>saving</span>}>
        <FormSettingRow control={form.control} name="proxy_host" label="Bind Host" description="Which local address to bind.">
          {(field) => <Input {...field} />}
        </FormSettingRow>
      </SettingsCard>
      <button type="button" onClick={refuse}>refuse</button>
    </Form>
  )
}

describe('SettingsCard + FormSettingRow', () => {
  afterEach(cleanup)

  it('labels the control and shows a server refusal on its field', () => {
    render(<Harness />)
    expect(screen.getByText('NNTP Proxy Server')).toBeTruthy()
    expect(screen.getByText('saving')).toBeTruthy()
    const input = screen.getByLabelText('Bind Host')
    expect(input.value).toBe('0.0.0.0')

    fireEvent.click(screen.getByText('refuse'))
    expect(screen.getByText('"a" is not an address of this machine')).toBeTruthy()
    expect(input.getAttribute('aria-invalid')).toBe('true')
  })
})
