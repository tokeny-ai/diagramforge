import React from 'react';
import { Select, type SelectOption as BaseSelectOption } from '@tokeny/ui';

export interface SelectOption<T extends string = string> {
  value: T;
  label: string;
  description?: string;
  disabled?: boolean;
  icon?: React.ReactNode;
  badges?: readonly string[];
}

export interface SelectDropdownProps<T extends string = string> {
  value: T;
  options: readonly SelectOption<T>[];
  onChange: (value: T) => void;
  placeholder?: string;
  disabled?: boolean;
  size?: 'xs' | 'sm' | 'md';
  variant?: 'default' | 'ghost' | 'pill';
  leadingIcon?: React.ReactNode;
  align?: 'left' | 'right';
  minMenuWidth?: number;
  className?: string;
  buttonClassName?: string;
  'aria-label'?: string;
  'data-testid'?: string;
  title?: string;
  menuTitle?: string;
  footer?: (close: () => void) => React.ReactNode;
}

/**
 * 绘界泛型下拉适配层：统一由 @tokeny/ui 的 Portal Select 驱动。
 */
export function SelectDropdown<T extends string = string>({
  value,
  options,
  onChange,
  placeholder = '请选择',
  disabled = false,
  size = 'sm',
  variant = 'default',
  leadingIcon,
  align = 'left',
  minMenuWidth = 128,
  className = '',
  buttonClassName = '',
  'aria-label': ariaLabel,
  'data-testid': dataTestId,
  title,
  menuTitle,
  footer,
}: SelectDropdownProps<T>): React.ReactElement {
  return (
    <Select
      value={value}
      options={options as readonly BaseSelectOption[] as BaseSelectOption[]}
      onValueChange={(next) => {
        if (next !== null) onChange(next as T);
      }}
      placeholder={placeholder}
      disabled={disabled}
      size={size}
      variant={variant}
      leadingIcon={leadingIcon}
      align={align === 'right' ? 'end' : 'start'}
      minMenuWidth={minMenuWidth}
      wrapperClassName={className}
      className={buttonClassName}
      aria-label={ariaLabel}
      data-testid={dataTestId}
      title={title}
      menuTitle={menuTitle}
      footer={footer}
    />
  );
}
