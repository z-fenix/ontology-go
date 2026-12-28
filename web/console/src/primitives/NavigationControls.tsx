import type { ReactNode } from "react";
import { Radio as AriaRadio, RadioGroup as AriaRadioGroup, Tab as AriaTab, TabList as AriaTabList, TabPanel as AriaTabPanel, Tabs as AriaTabs } from "react-aria-components";
import { X } from "lucide-react";

export interface TabItem {
  id: string;
  label: string;
  count?: number;
  disabled?: boolean;
  content?: ReactNode;
}

export interface TabsBarProps {
  items: TabItem[];
  selectedKey: string;
  onSelectionChange: (key: string) => void;
  "aria-label": string;
  className?: string;
}

export function TabsBar({ items, selectedKey, onSelectionChange, "aria-label": ariaLabel, className = "" }: TabsBarProps) {
  const hasContent = items.some((it) => it.content !== undefined);
  return (
    <AriaTabs
      selectedKey={selectedKey}
      onSelectionChange={(key) => onSelectionChange(String(key))}
      className={`flex flex-col ${className}`}
    >
      <AriaTabList
        aria-label={ariaLabel}
        className="flex items-center gap-5 border-b h-9 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        {items.map((item) => (
          <AriaTab
            key={item.id}
            id={item.id}
            isDisabled={item.disabled}
            data-testid={`tab-${item.id}`}
            className="h-9 inline-flex items-center gap-1.5 text-[13px] cursor-pointer outline-none border-b-2 border-transparent -mb-px whitespace-nowrap data-[selected]:font-semibold data-[disabled]:opacity-40 data-[disabled]:cursor-not-allowed"
            style={({ isSelected }) => ({
              borderBottomColor: isSelected ? "var(--er-accent)" : "transparent",
              color: isSelected ? "var(--er-accent)" : "var(--er-text-2)",
            })}
          >
            <span>{item.label}</span>
            {item.count !== undefined && (
              <span
                className="px-1.5 py-0.5 rounded-full text-[11px] er-mono leading-none"
                style={{
                  background: "var(--er-subtle)",
                  color: "var(--er-text-2)",
                }}
              >
                {item.count}
              </span>
            )}
          </AriaTab>
        ))}
      </AriaTabList>
      {hasContent &&
        items.map((item) => (
          <AriaTabPanel key={item.id} id={item.id} className="outline-none flex-1 min-h-0">
            {item.content}
          </AriaTabPanel>
        ))}
    </AriaTabs>
  );
}

export interface ViewSwitchOption {
  value: string;
  label: string;
  icon?: ReactNode;
  disabled?: boolean;
}

export interface ViewSwitchProps {
  "aria-label": string;
  value: string;
  onChange: (value: string) => void;
  options: ViewSwitchOption[];
  className?: string;
}

export function ViewSwitch({ "aria-label": ariaLabel, value, onChange, options, className = "" }: ViewSwitchProps) {
  return (
    <AriaRadioGroup
      aria-label={ariaLabel}
      value={value}
      onChange={onChange}
      orientation="horizontal"
      className={`inline-flex items-center h-8 p-0.5 rounded-[4px] border ${className}`}
      style={{
        background: "var(--er-subtle)",
        borderColor: "var(--er-line)",
      }}
    >
      {options.map((opt) => (
        <AriaRadio
          key={opt.value}
          value={opt.value}
          isDisabled={opt.disabled}
          className="h-[26px] px-2.5 rounded-[3px] inline-flex items-center gap-1.5 text-[12px] cursor-pointer outline-none whitespace-nowrap data-[disabled]:opacity-40"
          style={({ isSelected }) => ({
            background: isSelected ? "var(--er-canvas)" : "transparent",
            color: isSelected ? "var(--er-text)" : "var(--er-text-2)",
            fontWeight: isSelected ? 600 : 400,
          })}
        >
          {opt.icon}
          <span>{opt.label}</span>
        </AriaRadio>
      ))}
    </AriaRadioGroup>
  );
}

export interface FilterChipProps {
  label: string;
  onRemove?: () => void;
  removeLabel?: string;
  "data-testid"?: string;
}

export function FilterChip({ label, onRemove, removeLabel = "移除筛选条件", "data-testid": testId }: FilterChipProps) {
  return (
    <span
      tabIndex={onRemove ? 0 : undefined}
      data-testid={testId}
      onKeyDown={(e) => {
        if (onRemove && (e.key === "Delete" || e.key === "Backspace")) {
          e.preventDefault();
          onRemove();
        }
      }}
      className="h-7 px-2 rounded-[4px] border inline-flex items-center gap-1.5 text-[12px] whitespace-nowrap"
      style={{
        background: "var(--er-subtle)",
        borderColor: "var(--er-line)",
        color: "var(--er-text)",
      }}
    >
      <span>{label}</span>
      {onRemove && (
        <button
          type="button"
          onClick={onRemove}
          aria-label={removeLabel}
          className="h-4 w-4 inline-flex items-center justify-center rounded-[3px] border-0 bg-transparent cursor-pointer"
          style={{ color: "var(--er-text-3)" }}
        >
          <X size={12} />
        </button>
      )}
    </span>
  );
}
