// The console uses Iconsax in the Bulk variant only. Import icons from here,
// never from 'iconsax-reactjs' directly, so the variant can't drift.
import {
  Activity,
  AddCircle,
  ArrowDown2,
  ArrowLeft2,
  ArrowRight2,
  Box,
  Clock,
  CloseCircle,
  Cloud,
  Code1,
  Command,
  Copy,
  CopySuccess,
  Danger,
  Devices,
  DirectSend,
  DocumentDownload,
  DocumentText,
  Driver,
  Edit2,
  Element3,
  Eye,
  EyeSlash,
  FingerScan,
  Global,
  HamburgerMenu,
  InfoCircle,
  Key,
  KeySquare,
  Layer,
  Link2,
  Lock,
  Login,
  LogoutCurve,
  Mobile,
  Monitor,
  Moon,
  More,
  PasswordCheck,
  Personalcard,
  Profile2User,
  ProfileCircle,
  Refresh2,
  ScanBarcode,
  SearchNormal1,
  Setting2,
  ShieldSecurity,
  ShieldTick,
  Sms,
  Strongbox2,
  Sun1,
  TickCircle,
  Trash,
  Unlock,
  UserAdd,
  Warning2,
  type Icon as IconsaxIcon,
} from 'iconsax-reactjs'
import type { ComponentType, SVGAttributes } from 'react'

export interface IconProps extends Omit<SVGAttributes<SVGElement>, 'color'> {
  size?: number
}
export type IconComponent = ComponentType<IconProps>

function bulk(Base: IconsaxIcon, name: string): IconComponent {
  const C = ({ size = 20, className, ...rest }: IconProps) => (
    <Base
      {...rest}
      variant="Bulk"
      color="currentColor"
      size={size}
      aria-hidden={rest['aria-label'] ? undefined : true}
      className={className ? `icon ${className}` : 'icon'}
    />
  )
  C.displayName = `Icon(${name})`
  return C
}

export const IconOverview = bulk(Element3, 'Overview')
export const IconPods = bulk(Box, 'Pods')
export const IconDeploy = bulk(DirectSend, 'Deploy')
export const IconEndpoints = bulk(Global, 'Endpoints')
export const IconSecrets = bulk(Key, 'Secrets')
export const IconNodes = bulk(Driver, 'Nodes')
export const IconUsers = bulk(Profile2User, 'Users')
export const IconRoles = bulk(ShieldTick, 'Roles')
export const IconInvites = bulk(Sms, 'Invites')
export const IconAudit = bulk(DocumentText, 'Audit')
export const IconSettings = bulk(Setting2, 'Settings')
export const IconAccount = bulk(ProfileCircle, 'Account')
export const IconLogout = bulk(LogoutCurve, 'Logout')
export const IconSun = bulk(Sun1, 'Sun')
export const IconMoon = bulk(Moon, 'Moon')
export const IconSystem = bulk(Monitor, 'System')
export const IconMenu = bulk(HamburgerMenu, 'Menu')
export const IconClose = bulk(CloseCircle, 'Close')
export const IconAdd = bulk(AddCircle, 'Add')
export const IconTrash = bulk(Trash, 'Trash')
export const IconEdit = bulk(Edit2, 'Edit')
export const IconCopy = bulk(Copy, 'Copy')
export const IconCopied = bulk(CopySuccess, 'Copied')
export const IconCheck = bulk(TickCircle, 'Check')
export const IconInfo = bulk(InfoCircle, 'Info')
export const IconWarning = bulk(Warning2, 'Warning')
export const IconDanger = bulk(Danger, 'Danger')
export const IconChevronDown = bulk(ArrowDown2, 'ChevronDown')
export const IconChevronRight = bulk(ArrowRight2, 'ChevronRight')
export const IconBack = bulk(ArrowLeft2, 'Back')
export const IconMore = bulk(More, 'More')
export const IconEye = bulk(Eye, 'Eye')
export const IconEyeOff = bulk(EyeSlash, 'EyeOff')
export const IconSearch = bulk(SearchNormal1, 'Search')
export const IconRefresh = bulk(Refresh2, 'Refresh')
export const IconPhone = bulk(Mobile, 'Phone')
export const IconPasskey = bulk(FingerScan, 'Passkey')
export const IconScan = bulk(ScanBarcode, 'Scan')
export const IconDevices = bulk(Devices, 'Devices')
export const IconClock = bulk(Clock, 'Clock')
export const IconUserAdd = bulk(UserAdd, 'UserAdd')
export const IconDownload = bulk(DocumentDownload, 'Download')
export const IconLock = bulk(Lock, 'Lock')
export const IconUnlock = bulk(Unlock, 'Unlock')
export const IconShield = bulk(ShieldSecurity, 'Shield')
export const IconPassword = bulk(PasswordCheck, 'Password')
export const IconCode = bulk(Code1, 'Code')
export const IconCommand = bulk(Command, 'Command')
export const IconKeySquare = bulk(KeySquare, 'KeySquare')
export const IconLink = bulk(Link2, 'Link')
export const IconLayer = bulk(Layer, 'Layer')
export const IconCloud = bulk(Cloud, 'Cloud')
export const IconLogin = bulk(Login, 'Login')
export const IconRecovery = bulk(Strongbox2, 'Recovery')
export const IconPerson = bulk(Personalcard, 'Person')
export const IconActivity = bulk(Activity, 'Activity')
