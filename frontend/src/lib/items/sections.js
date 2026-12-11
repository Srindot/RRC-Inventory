// Extra parts of the item page (/items/[ref]), so other features can add to
// it without editing the page itself.
//
// Each entry is a Svelte component that gets these props:
//     item     the item (catalogue view: fields, location_path, out loans)
//     detail   the whole GET /api/catalogue/items/:ref response
//     user     the logged-in user, or null
//     reload   call it after a change to reload the page's data
//
// ITEM_CARDS are cards. `column` is 'main' (wide, under the details) or
// 'side' (narrow, next to the photo); `order` sorts them (lower first; the
// built-in cards use 10 for documents and 20 for history in 'main').
//     { key: 'maintenance', component: MaintenanceCard, column: 'main', order: 15 }
//
// ITEM_FACTS are extra lines in the details list, e.g. "Requires training".
// The component renders a <dt> and a <dd> (or nothing when not relevant).
//     { key: 'training', component: TrainingFact, order: 10 }
//
// Add one import and one entry per feature, nothing else.

import MaintenanceCard from './MaintenanceCard.svelte';
import TrainingFact from './TrainingFact.svelte';

/** @type {{ key: string, component: any, column: 'main' | 'side', order?: number }[]} */
export const ITEM_CARDS = [
    { key: 'maintenance', component: MaintenanceCard, column: 'main', order: 15 }
];

/** @type {{ key: string, component: any, order?: number }[]} */
export const ITEM_FACTS = [
    { key: 'training', component: TrainingFact, order: 10 }
];

/** Cards for one column, in order. */
export function cardsFor(column) {
    return ITEM_CARDS.filter((c) => c.column === column).sort((a, b) => (a.order ?? 50) - (b.order ?? 50));
}

export function facts() {
    return [...ITEM_FACTS].sort((a, b) => (a.order ?? 50) - (b.order ?? 50));
}
