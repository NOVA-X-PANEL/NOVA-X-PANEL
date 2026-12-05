/// <reference types="vite/client" />

interface SubPageData {
  sId?: string;
  enabled?: boolean;
  download?: string;
  upload?: string;
  total?: string;
  used?: string;
  remained?: string;
  totalByte?: string | number;
  expire?: string | number;
  lastOnline?: string | number;
  subUrl?: string;
  subJsonUrl?: string;
  subClashUrl?: string;
  subTitle?: string;
  subSupportUrl?: string;
  subUpdates?: number;
  links?: string[];
  emails?: string[];
  datepicker?: 'gregorian' | 'jalalian';
  announce?: string;
  downloadByte?: string | number;
  uploadByte?: string | number;
  usedByte?: string | number;
  openvpn?: {
    enabled?: boolean;
    name?: string;
    password?: string;
    downloadUrl?: string;
    /** Per-inbound profiles (multi-inbound delivery). */
    profiles?: {
      name: string;
      remark?: string;
      inboundId?: number;
      proto?: string;
      port?: number;
      downloadUrl: string;
    }[];
    allInOneUrl?: string;
  } | null;
  openconnect?: {
    enabled?: boolean;
    name?: string;
    password?: string;
    server?: string;
    port?: number;
    certPin?: string;
    url?: string;
  } | null;
  l2tp?: {
    enabled?: boolean;
    name?: string;
    password?: string;
    server?: string;
    psk?: string;
    mobileconfigUrl?: string;
    ikev2?: {
      server?: string;
      username?: string;
      password?: string;
      remoteId?: string;
    };
  } | null;
  plan?: {
    used?: number;
    up?: number;
    down?: number;
    limit?: number;
    expiry?: number;
    combined?: boolean;
  } | null;
}

interface Window {
  X_UI_BASE_PATH?: string;
  X_UI_CUR_VER?: string;
  X_UI_DB_TYPE?: string;
  __SUB_PAGE_DATA__?: SubPageData;
}

declare module 'persian-calendar-suite' {
  import type { ComponentType, ReactNode } from 'react';

  type DateInput = string | number | null;
  type OutputFormat = 'iso' | 'shamsi' | 'gregorian' | 'hijri' | 'timestamp';

  interface PersianDateTimePickerProps {
    value?: DateInput;
    onChange?: (value: number | string | null) => void;
    defaultValue?: string | number | 'now' | null;
    showTime?: boolean;
    minuteStep?: number;
    outputFormat?: OutputFormat;
    showFooter?: boolean;
    theme?: Record<string, unknown>;
    disabledHours?: number[];
    minDate?: string | Date | null;
    maxDate?: string | Date | null;
    enabledDates?: string[] | null;
    disabledDates?: string[] | null;
    disabledWeekDays?: number[];
    persianNumbers?: boolean;
    rtlCalendar?: boolean;
    placeholder?: string;
    disabled?: boolean;
    className?: string;
    children?: ReactNode;
  }

  export const PersianDateTimePicker: ComponentType<PersianDateTimePickerProps>;
  export const PersianCalendar: ComponentType<Record<string, unknown>>;
  export const PersianDateRangePicker: ComponentType<Record<string, unknown>>;
  export const PersianTimePicker: ComponentType<Record<string, unknown>>;
  export const PersianTimeline: ComponentType<Record<string, unknown>>;
}
