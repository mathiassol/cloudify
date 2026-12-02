import { forwardRef, useState, type InputHTMLAttributes, type SelectHTMLAttributes, type TextareaHTMLAttributes } from 'react'
import { IconEye, IconEyeOff } from '../icons'
import { cx } from './cx'

export interface InputProps extends Omit<InputHTMLAttributes<HTMLInputElement>, 'size'> {
  mono?: boolean
  size?: 'md' | 'sm'
}

export const Input = forwardRef<HTMLInputElement, InputProps>(function Input({ mono, size = 'md', className, ...rest }, ref) {
  return <input ref={ref} className={cx('input', mono && 'input--mono', size === 'sm' && 'input--sm', className)} {...rest} />
})

export const PasswordInput = forwardRef<HTMLInputElement, Omit<InputProps, 'type'>>(function PasswordInput(props, ref) {
  const [show, setShow] = useState(false)
  return (
    <div className="input-wrap">
      <Input ref={ref} type={show ? 'text' : 'password'} spellCheck={false} autoCapitalize="off" {...props} />
      <button
        type="button"
        className="input-wrap__btn"
        onClick={() => setShow((s) => !s)}
        aria-label={show ? 'Hide password' : 'Show password'}
        aria-pressed={show}
        tabIndex={-1}
      >
        {show ? <IconEyeOff size={18} /> : <IconEye size={18} />}
      </button>
    </div>
  )
})

export interface SelectProps extends Omit<SelectHTMLAttributes<HTMLSelectElement>, 'size'> {
  size?: 'md' | 'sm'
}

export const Select = forwardRef<HTMLSelectElement, SelectProps>(function Select({ size = 'md', className, ...rest }, ref) {
  return <select ref={ref} className={cx('select', size === 'sm' && 'select--sm', className)} {...rest} />
})

export const Textarea = forwardRef<HTMLTextAreaElement, TextareaHTMLAttributes<HTMLTextAreaElement>>(function Textarea(
  { className, ...rest },
  ref,
) {
  return <textarea ref={ref} className={cx('textarea', className)} {...rest} />
})
