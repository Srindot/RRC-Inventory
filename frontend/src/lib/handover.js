// "I have this now": asks how many (when there are several) and builds the
// hand-over request. Returns the request body, or null if cancelled.
//
// Inventory managers move a loan straight away. A loan made with an account
// moves once its holder confirms, so nothing is asked here beyond the count.
// A loan from before accounts still needs the phone number it was made with.
import { can } from '$lib/auth.js';

/**
 * @param {any} user the logged-in user
 * @param {any} loan the loan being taken over
 * @param {string} [itemName] the item's name, if the loan doesn't carry it
 * @returns {{ accept: boolean, quantity: number, phone?: string } | null}
 */
export function handoverRequest(user, loan, itemName) {
    const holder = loan.borrower_name || 'the current holder';
    const name = itemName || loan.item_name;
    let quantity = loan.quantity_borrowed || 1;
    if (quantity > 1) {
        const answer = prompt(`${holder} has ${quantity} × ${name}. How many do you have now?`, String(quantity));
        if (answer === null) return null;
        const n = Number(answer.trim());
        if (!Number.isInteger(n) || n < 1 || n > quantity) {
            alert(`Enter a whole number from 1 to ${quantity}.`);
            return null;
        }
        quantity = n;
    }
    const what = quantity === 1 ? name : `${quantity} × ${name}`;
    const body = { accept: true, quantity };
    if (can(user, 'manage_inventory')) {
        return confirm(`Move ${what} from ${holder} to your account?`) ? body : null;
    }
    if (loan.user_id) {
        return confirm(`Take ${what} over from ${holder}?\n\n${holder} is asked to confirm they gave it to you; it moves to your account once they do, and you're responsible for it.`)
            ? body
            : null;
    }
    // Borrowed before accounts: the phone it was borrowed with is the proof
    const phone = prompt(`Take ${what} over from ${holder}?\n\nIt moves to your account and you're responsible for it. Enter the phone number ${holder} borrowed it with:`);
    if (phone === null) return null;
    return { ...body, phone };
}
