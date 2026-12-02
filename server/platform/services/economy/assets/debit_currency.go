package assets

import "context"

// DebitCurrency spends an exact unsigned amount from a locked wallet. The
// debit and its receipt commit with any other operations using this writer.
func (w Writer) DebitCurrency(ctx context.Context, source, receipt, currency string, amount uint64) (WalletChange, bool, error) {
	if w.tx == nil || !validReceipt(source, receipt) || !ValidCurrency(currency) || amount == 0 {
		return WalletChange{}, false, ErrInvalid
	}
	cost := WalletBalances{currency: amount}
	var change WalletChange
	if found, err := w.readDelivery(ctx, source, receipt, cost, &change); err != nil || found {
		return change, found, err
	}
	wallet, err := ReadWallet(ctx, w.tx, w.character)
	if err != nil {
		return WalletChange{}, false, err
	}
	before := wallet[currency]
	if before < amount {
		return WalletChange{}, false, nil
	}
	after := before - amount
	if err := w.writeExactWallet(ctx, source, receipt, wallet, WalletBalances{currency: after}, ItemStack{}); err != nil {
		return WalletChange{}, false, err
	}
	change = WalletChange{CharacterID: w.character, Currency: currency, Previous: before, Current: after}
	if err := w.recordDelivery(ctx, source, receipt, cost, change); err != nil {
		return WalletChange{}, false, err
	}
	return change, true, nil
}
