import Content from "./context-menu-content.svelte";
import Item from "./context-menu-item.svelte";
import Portal from "./context-menu-portal.svelte";
import Separator from "./context-menu-separator.svelte";
import Shortcut from "./context-menu-shortcut.svelte";
import Trigger from "./context-menu-trigger.svelte";
import Root from "./context-menu.svelte";

export {
	Root,
	Portal,
	Item,
	Trigger,
	Content,
	Shortcut,
	Separator,
	//
	Root as ContextMenu,
	Portal as ContextMenuPortal,
	Item as ContextMenuItem,
	Content as ContextMenuContent,
	Trigger as ContextMenuTrigger,
	Shortcut as ContextMenuShortcut,
	Separator as ContextMenuSeparator,
};
