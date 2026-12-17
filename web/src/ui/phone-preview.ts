import type { ComponentType, MouseEvent } from "react";
import type { Route } from "../lib/router";

/** The narrow presentational surface the Interface Layout workbench previews. The shell registers the real
 *  PhoneTabBarView (which stays owned by views/PhoneTabBar.tsx for placement governance); previews read this
 *  panel-side seam instead of importing the shell host. This lives outside the headless core/ui-contracts directory
 *  because it carries React component types. Registration happens once at shell startup, before any preview renders,
 *  so a plain accessor is sufficient. */
export type PhonePreviewTab = "assistant" | "agents" | "messages" | "external" | "settings";
export type PhonePreviewOptionalTab = "messages" | "external";

export interface PhoneTabBarPreviewProps {
  tab: PhonePreviewTab;
  waiting: number;
  showMessages?: boolean;
  showExternal?: boolean;
  optionalTabs?: readonly PhonePreviewOptionalTab[];
  onNavigate?: (event: MouseEvent<HTMLAnchorElement>, to: Route) => void;
}

let phoneTabBarView: ComponentType<PhoneTabBarPreviewProps> | null = null;

export function registerPhoneTabBarView(component: ComponentType<PhoneTabBarPreviewProps>): void {
  phoneTabBarView = component;
}

export function getPhoneTabBarView(): ComponentType<PhoneTabBarPreviewProps> | null {
  return phoneTabBarView;
}
