import { useId } from "react";
import {
  Button as AriaButton,
  Checkbox as AriaCheckbox,
  FieldError as AriaFieldError,
  Input as AriaInput,
  Label as AriaLabel,
  ListBox as AriaListBox,
  ListBoxItem as AriaListBoxItem,
  Popover as AriaPopover,
  Radio as AriaRadio,
  RadioGroup as AriaRadioGroup,
  SearchField as AriaSearchField,
  Select as AriaSelect,
  SelectValue as AriaSelectValue,
  Switch as AriaSwitch,
  Text as AriaText,
  TextArea as AriaTextArea,
  TextField as AriaTextField,
} from "react-aria-components";
import { Check, ChevronDown, Minus, Search, X } from "lucide-react";

export interface TextFieldProps {
  label: string;
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  required?: boolean;
  requiredLabel?: string;
  disabled?: boolean;
  readOnly?: boolean;
  errorMessage?: string;
  description?: string;
  unit?: string;
  type?: string;
  className?: string;
  "data-testid"?: string;
}

export function TextField({
  label,
  value,
  onChange,
  placeholder,
  required,
  requiredLabel = "必填",
  disabled,
  readOnly,
  errorMessage,
  description,
  unit,
  type = "text",
  className = "",
  "data-testid": testId,
}: TextFieldProps) {
  const invalid = Boolean(errorMessage);
  return (
    <AriaTextField
      value={value}
      onChange={onChange}
      isRequired={required}
      isDisabled={disabled}
      isReadOnly={readOnly}
      isInvalid={invalid}
      type={type}
      className={`flex flex-col gap-1 ${className}`}
    >
      <AriaLabel className="text-[12px] font-medium flex items-center gap-1.5" style={{ color: "var(--er-text-2)" }}>
        <span>{label}</span>
        {required && (
          <span className="text-[11px] font-medium" style={{ color: "var(--er-danger)" }}>
            {requiredLabel}
          </span>
        )}
      </AriaLabel>
      <div className="relative flex items-center">
        <AriaInput
          placeholder={placeholder}
          data-testid={testId}
          className="h-8 w-full rounded-[4px] border px-2.5 text-[13px] outline-none"
          style={{
            background: disabled ? "var(--er-inset)" : readOnly ? "var(--er-subtle)" : "var(--er-canvas)",
            borderColor: invalid ? "var(--er-danger)" : "var(--er-control)",
            color: disabled ? "var(--er-text-3)" : "var(--er-text)",
            paddingRight: unit ? "44px" : undefined,
          }}
        />
        {unit && (
          <span
            className="absolute right-2.5 text-[12px] er-mono pointer-events-none"
            style={{ color: "var(--er-text-3)" }}
          >
            {unit}
          </span>
        )}
      </div>
      {description && !invalid && (
        <AriaText slot="description" className="text-[12px]" style={{ color: "var(--er-text-3)" }}>
          {description}
        </AriaText>
      )}
      {invalid && (
        <AriaFieldError className="text-[12px]" style={{ color: "var(--er-danger)" }}>
          {errorMessage}
        </AriaFieldError>
      )}
    </AriaTextField>
  );
}

export interface SearchFieldProps {
  label?: string;
  "aria-label"?: string;
  value: string;
  onChange: (value: string) => void;
  onSubmit?: (value: string) => void;
  placeholder?: string;
  disabled?: boolean;
  className?: string;
  "data-testid"?: string;
}

export function SearchField({
  label,
  "aria-label": ariaLabel,
  value,
  onChange,
  onSubmit,
  placeholder,
  disabled,
  className = "",
  "data-testid": testId,
}: SearchFieldProps) {
  return (
    <AriaSearchField
      value={value}
      onChange={onChange}
      onSubmit={onSubmit}
      isDisabled={disabled}
      aria-label={label ? undefined : ariaLabel || placeholder || "Search"}
      className={`flex flex-col gap-1 ${className}`}
    >
      {label && (
        <AriaLabel className="text-[12px] font-medium" style={{ color: "var(--er-text-2)" }}>
          {label}
        </AriaLabel>
      )}
      <div className="relative flex items-center">
        <Search
          size={14}
          className="absolute left-2.5 pointer-events-none"
          style={{ color: "var(--er-text-3)" }}
          aria-hidden="true"
        />
        <AriaInput
          placeholder={placeholder}
          data-testid={testId}
          className="h-8 w-full rounded-[4px] border pl-8 pr-7 text-[13px] outline-none"
          style={{
            background: disabled ? "var(--er-inset)" : "var(--er-canvas)",
            borderColor: "var(--er-control)",
            color: "var(--er-text)",
          }}
        />
        {value && !disabled && (
          <AriaButton
            aria-label="Clear search"
            className="absolute right-1.5 h-5 w-5 inline-flex items-center justify-center rounded-[4px] border-0 bg-transparent cursor-pointer"
            style={{ color: "var(--er-text-3)" }}
          >
            <X size={13} />
          </AriaButton>
        )}
      </div>
    </AriaSearchField>
  );
}

export interface TextAreaFieldProps {
  label: string;
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  rows?: number;
  required?: boolean;
  requiredLabel?: string;
  maxRunes?: number;
  disabled?: boolean;
  readOnly?: boolean;
  errorMessage?: string;
  description?: string;
  className?: string;
  "data-testid"?: string;
}

export function countTrimmedRunes(text: string): number {
  return Array.from(text.trim()).length;
}

export function TextAreaField({
  label,
  value,
  onChange,
  placeholder,
  rows = 3,
  required,
  requiredLabel = "必填",
  maxRunes,
  disabled,
  readOnly,
  errorMessage,
  description,
  className = "",
  "data-testid": testId,
}: TextAreaFieldProps) {
  const runeCount = countTrimmedRunes(value);
  const overLimit = maxRunes !== undefined && runeCount > maxRunes;
  const invalid = Boolean(errorMessage) || overLimit;

  return (
    <AriaTextField
      value={value}
      onChange={onChange}
      isRequired={required}
      isDisabled={disabled}
      isReadOnly={readOnly}
      isInvalid={invalid}
      className={`flex flex-col gap-1 ${className}`}
    >
      <div className="flex items-center justify-between gap-2">
        <AriaLabel className="text-[12px] font-medium flex items-center gap-1.5" style={{ color: "var(--er-text-2)" }}>
          <span>{label}</span>
          {required && (
            <span className="text-[11px] font-medium" style={{ color: "var(--er-danger)" }}>
              {requiredLabel}
            </span>
          )}
        </AriaLabel>
        {maxRunes !== undefined && (
          <span
            className="text-[12px] er-mono"
            style={{ color: overLimit ? "var(--er-danger)" : "var(--er-text-3)" }}
            data-testid={testId ? `${testId}-counter` : undefined}
          >
            {runeCount}/{maxRunes}
          </span>
        )}
      </div>
      <AriaTextArea
        rows={rows}
        placeholder={placeholder}
        data-testid={testId}
        className="w-full rounded-[4px] border px-2.5 py-2 text-[13px] leading-[20px] outline-none resize-y"
        style={{
          background: disabled ? "var(--er-inset)" : readOnly ? "var(--er-subtle)" : "var(--er-canvas)",
          borderColor: invalid ? "var(--er-danger)" : "var(--er-control)",
          color: disabled ? "var(--er-text-3)" : "var(--er-text)",
        }}
      />
      {description && !errorMessage && (
        <AriaText slot="description" className="text-[12px]" style={{ color: "var(--er-text-3)" }}>
          {description}
        </AriaText>
      )}
      {errorMessage && (
        <AriaFieldError className="text-[12px]" style={{ color: "var(--er-danger)" }}>
          {errorMessage}
        </AriaFieldError>
      )}
    </AriaTextField>
  );
}

export interface SelectOption {
  value: string;
  label: string;
  description?: string;
  disabled?: boolean;
}

export interface SelectFieldProps {
  label?: string;
  "aria-label"?: string;
  value: string;
  onChange: (value: string) => void;
  options: SelectOption[];
  placeholder?: string;
  required?: boolean;
  requiredLabel?: string;
  disabled?: boolean;
  errorMessage?: string;
  className?: string;
  "data-testid"?: string;
}

export function SelectField({
  label,
  "aria-label": ariaLabel,
  value,
  onChange,
  options,
  placeholder = "请选择",
  required,
  requiredLabel = "必填",
  disabled,
  errorMessage,
  className = "",
  "data-testid": testId,
}: SelectFieldProps) {
  const invalid = Boolean(errorMessage);
  return (
    <AriaSelect
      selectedKey={value || null}
      onSelectionChange={(key) => {
        if (key != null) onChange(String(key));
      }}
      isDisabled={disabled}
      isRequired={required}
      isInvalid={invalid}
      placeholder={placeholder}
      aria-label={label ? undefined : ariaLabel || placeholder}
      className={`flex flex-col gap-1 ${className}`}
    >
      {label && (
        <AriaLabel className="text-[12px] font-medium flex items-center gap-1.5" style={{ color: "var(--er-text-2)" }}>
          <span>{label}</span>
          {required && (
            <span className="text-[11px] font-medium" style={{ color: "var(--er-danger)" }}>
              {requiredLabel}
            </span>
          )}
        </AriaLabel>
      )}
      <AriaButton
        data-testid={testId}
        className="h-8 w-full rounded-[4px] border px-2.5 text-[13px] flex items-center justify-between gap-2 cursor-pointer text-left"
        style={{
          background: disabled ? "var(--er-inset)" : "var(--er-canvas)",
          borderColor: invalid ? "var(--er-danger)" : "var(--er-control)",
          color: disabled ? "var(--er-text-3)" : "var(--er-text)",
        }}
      >
        <AriaSelectValue className="truncate" />
        <ChevronDown size={14} className="shrink-0" style={{ color: "var(--er-text-3)" }} aria-hidden="true" />
      </AriaButton>
      <AriaPopover
        className="min-w-[var(--trigger-width)] max-h-[280px] overflow-y-auto rounded-[6px] border p-1 z-50"
        style={{
          background: "var(--er-canvas)",
          borderColor: "var(--er-line)",
          boxShadow: "var(--er-shadow-overlay)",
        }}
      >
        <AriaListBox items={options} className="outline-none">
          {(opt) => (
            <AriaListBoxItem
              id={opt.value}
              textValue={opt.label}
              isDisabled={opt.disabled}
              className="px-2.5 py-1.5 rounded-[4px] text-[13px] cursor-pointer outline-none flex items-center justify-between gap-2 data-[focused]:bg-[var(--er-subtle)] data-[selected]:font-semibold data-[selected]:bg-[var(--er-accent-bg)] data-[selected]:text-[var(--er-accent)] data-[disabled]:opacity-50"
            >
              {({ isSelected }) => (
                <>
                  <div className="min-w-0">
                    <div className="truncate">{opt.label}</div>
                    {opt.description && (
                      <div className="text-[12px] truncate" style={{ color: "var(--er-text-3)" }}>
                        {opt.description}
                      </div>
                    )}
                  </div>
                  {isSelected && <Check size={14} className="shrink-0" />}
                </>
              )}
            </AriaListBoxItem>
          )}
        </AriaListBox>
      </AriaPopover>
      {invalid && (
        <AriaFieldError className="text-[12px]" style={{ color: "var(--er-danger)" }}>
          {errorMessage}
        </AriaFieldError>
      )}
    </AriaSelect>
  );
}

export interface CheckboxFieldProps {
  label?: string;
  "aria-label"?: string;
  checked: boolean;
  indeterminate?: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  readOnly?: boolean;
  className?: string;
  "data-testid"?: string;
}

export function CheckboxField({
  label,
  "aria-label": ariaLabel,
  checked,
  indeterminate,
  onChange,
  disabled,
  readOnly,
  className = "",
  "data-testid": testId,
}: CheckboxFieldProps) {
  return (
    <AriaCheckbox
      isSelected={checked}
      isIndeterminate={indeterminate}
      onChange={onChange}
      isDisabled={disabled}
      isReadOnly={readOnly}
      aria-label={label ? undefined : ariaLabel}
      data-testid={testId}
      className={`inline-flex items-center gap-2 text-[13px] select-none cursor-pointer data-[disabled]:cursor-not-allowed data-[disabled]:opacity-60 ${className}`}
      style={{ color: "var(--er-text)" }}
    >
      {({ isSelected, isIndeterminate }) => (
        <>
          <span
            className="h-[14px] w-[14px] rounded-[3px] border inline-flex items-center justify-center shrink-0"
            style={{
              background: isSelected || isIndeterminate ? "var(--er-accent)" : "var(--er-canvas)",
              borderColor: isSelected || isIndeterminate ? "var(--er-accent)" : "var(--er-control)",
              color: "var(--er-on-accent)",
            }}
          >
            {isIndeterminate ? <Minus size={11} strokeWidth={3} /> : isSelected ? <Check size={11} strokeWidth={3} /> : null}
          </span>
          {label && <span>{label}</span>}
        </>
      )}
    </AriaCheckbox>
  );
}

export interface RadioGroupFieldProps {
  label: string;
  value: string;
  onChange: (value: string) => void;
  options: SelectOption[];
  orientation?: "vertical" | "horizontal";
  disabled?: boolean;
  className?: string;
}

export function RadioGroupField({
  label,
  value,
  onChange,
  options,
  orientation = "vertical",
  disabled,
  className = "",
}: RadioGroupFieldProps) {
  return (
    <AriaRadioGroup
      value={value}
      onChange={onChange}
      orientation={orientation}
      isDisabled={disabled}
      className={`flex flex-col gap-1.5 ${className}`}
    >
      <AriaLabel className="text-[12px] font-medium" style={{ color: "var(--er-text-2)" }}>
        {label}
      </AriaLabel>
      <div className={orientation === "horizontal" ? "flex flex-wrap items-center gap-4" : "flex flex-col gap-2"}>
        {options.map((opt) => (
          <AriaRadio
            key={opt.value}
            value={opt.value}
            isDisabled={opt.disabled}
            className="inline-flex items-center gap-2 text-[13px] cursor-pointer data-[disabled]:opacity-50"
            style={{ color: "var(--er-text)" }}
          >
            {({ isSelected }) => (
              <>
                <span
                  className="h-[14px] w-[14px] rounded-full border inline-flex items-center justify-center shrink-0"
                  style={{
                    borderColor: isSelected ? "var(--er-accent)" : "var(--er-control)",
                    background: "var(--er-canvas)",
                  }}
                >
                  {isSelected && (
                    <span className="h-[6px] w-[6px] rounded-full" style={{ background: "var(--er-accent)" }} />
                  )}
                </span>
                <span>{opt.label}</span>
              </>
            )}
          </AriaRadio>
        ))}
      </div>
    </AriaRadioGroup>
  );
}

export interface SwitchFieldProps {
  label?: string;
  "aria-label"?: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  readOnly?: boolean;
  className?: string;
  "data-testid"?: string;
}

export function SwitchField({
  label,
  "aria-label": ariaLabel,
  checked,
  onChange,
  disabled,
  readOnly,
  className = "",
  "data-testid": testId,
}: SwitchFieldProps) {
  const switchId = useId();
  return (
    <AriaSwitch
      id={switchId}
      isSelected={checked}
      onChange={onChange}
      isDisabled={disabled}
      isReadOnly={readOnly}
      aria-label={label ? undefined : ariaLabel}
      data-testid={testId}
      className={`inline-flex items-center gap-2 text-[13px] cursor-pointer select-none data-[disabled]:cursor-not-allowed data-[disabled]:opacity-60 ${className}`}
      style={{ color: "var(--er-text)" }}
    >
      {({ isSelected }) => (
        <>
          <span
            className="relative inline-flex h-[16px] w-[28px] shrink-0 items-center rounded-full transition-colors"
            style={{
              background: isSelected ? "var(--er-accent)" : "var(--er-control)",
              transitionDuration: "var(--er-duration-fast, 120ms)",
            }}
          >
            <span
              className="inline-block h-[12px] w-[12px] rounded-full bg-white transition-transform"
              style={{
                transform: isSelected ? "translateX(14px)" : "translateX(2px)",
                transitionDuration: "var(--er-duration-fast, 120ms)",
              }}
            />
          </span>
          {label && <span>{label}</span>}
        </>
      )}
    </AriaSwitch>
  );
}
