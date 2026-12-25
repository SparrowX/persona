import { abilityAccessCtrl, common, Permissions } from '@kit.AbilityKit';
import { calendarManager } from '@kit.CalendarKit';
import type { CalendarSystemEvent } from '../core/TodoCalendarDayCard';

const READ_CALENDAR: Permissions = 'ohos.permission.READ_CALENDAR';

export interface CalendarEventsReadResult {
  events: CalendarSystemEvent[];
  ok: boolean;
}

/**
 * Read-only `@kit.CalendarKit` system events bridge for the To-dos calendar.
 * All capability checks, permission reads, and queries are wrapped safely so
 * devices without `SystemCapability.Applications.CalendarData`, denied access,
 * or mock/headless runtimes return an empty list without throwing.
 */
export class NativeCalendarEvents {
  private static checkCapability(): 'supported' | 'unsupported' | 'error' {
    try {
      return canIUse('SystemCapability.Applications.CalendarData') ? 'supported' : 'unsupported';
    } catch (_) {
      return 'error';
    }
  }

  private static checkReadPermission(): 'granted' | 'denied' | 'error' {
    const cap = NativeCalendarEvents.checkCapability();
    if (cap === 'error') return 'error';
    if (cap === 'unsupported') return 'denied';
    try {
      const status = abilityAccessCtrl.createAtManager().getSelfPermissionStatus(READ_CALENDAR);
      return status === abilityAccessCtrl.PermissionStatus.GRANTED ? 'granted' : 'denied';
    } catch (_) {
      return 'error';
    }
  }

  static capabilitySupported(): boolean {
    return NativeCalendarEvents.checkCapability() === 'supported';
  }

  static hasReadPermission(): boolean {
    return NativeCalendarEvents.checkReadPermission() === 'granted';
  }

  static async requestReadPermission(context: common.Context | undefined): Promise<boolean> {
    if (!context || !NativeCalendarEvents.capabilitySupported()) return false;
    if (NativeCalendarEvents.hasReadPermission()) return true;
    try {
      const manager = abilityAccessCtrl.createAtManager();
      const status = manager.getSelfPermissionStatus(READ_CALENDAR);
      if (status === abilityAccessCtrl.PermissionStatus.NOT_DETERMINED) {
        await manager.requestPermissionsFromUser(context, [READ_CALENDAR]);
      } else {
        await manager.requestPermissionOnSetting(context, [READ_CALENDAR]);
      }
    } catch (_) {
      return false;
    }
    return NativeCalendarEvents.hasReadPermission();
  }

  static async readEvents(
    context: common.Context | undefined,
    startMs: number,
    endMs: number
  ): Promise<CalendarSystemEvent[]> {
    const res = await NativeCalendarEvents.readEventsChecked(context, startMs, endMs);
    return res.events;
  }

  static async readEventsChecked(
    context: common.Context | undefined,
    startMs: number,
    endMs: number
  ): Promise<CalendarEventsReadResult> {
    if (!context || !Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs <= startMs) {
      return { events: [], ok: true };
    }
    const permission = NativeCalendarEvents.checkReadPermission();
    if (permission === 'error') return { events: [], ok: false };
    if (permission !== 'granted') return { events: [], ok: true };
    try {
      const manager = calendarManager.getCalendarManager(context);
      const calendars = await manager.getAllCalendars();
      const collected: CalendarSystemEvent[] = [];
      const seen = new Set<string>();
      let hadError = false;

      for (const cal of calendars) {
        let calName = '';
        try {
          const account = cal.getAccount();
          calName = (account.displayName || account.name || '').trim();
        } catch (_) {
          calName = '';
        }

        let events: calendarManager.Event[] = [];
        try {
          events = await cal.queryEventInstances(startMs, endMs, undefined, [
            'id',
            'identifier',
            'title',
            'startTime',
            'endTime',
            'instanceStartTime',
            'instanceEndTime',
            'isAllDay'
          ]);
        } catch (_) {
          try {
            const filter = calendarManager.EventFilter.filterByTime(startMs, endMs);
            events = await cal.getEvents(filter, [
              'id',
              'identifier',
              'title',
              'startTime',
              'endTime',
              'isAllDay'
            ]);
          } catch (_inner) {
            hadError = true;
            events = [];
          }
        }

        for (const ev of events) {
          const evStart = ev.instanceStartTime || ev.startTime;
          const evEnd = ev.instanceEndTime || ev.endTime || evStart + 1;
          if (!Number.isFinite(evStart) || evEnd <= startMs || evStart >= endMs) continue;
          const title = (ev.title || '').trim();
          if (!title) continue;
          const baseId = ev.id !== undefined ? String(cal.id) + '/' + String(ev.id) : ev.identifier || title;
          const uid = baseId + '@' + String(Math.floor(evStart));
          if (seen.has(uid)) continue;
          seen.add(uid);
          collected.push({
            id: uid,
            title: title,
            startMs: evStart,
            endMs: evEnd,
            allDay: ev.isAllDay === true,
            calendarName: calName,
            isEvent: true
          });
        }
      }

      collected.sort((a: CalendarSystemEvent, b: CalendarSystemEvent) => {
        if (a.allDay !== b.allDay) return a.allDay ? -1 : 1;
        if (a.startMs !== b.startMs) return a.startMs - b.startMs;
        return a.title.localeCompare(b.title);
      });
      return { events: collected, ok: !hadError };
    } catch (_) {
      return { events: [], ok: false };
    }
  }
}
