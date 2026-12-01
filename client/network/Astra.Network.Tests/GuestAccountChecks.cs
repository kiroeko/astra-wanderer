using System.Net;
using System.Text.Json;
using Astra.Network;

internal static class GuestAccountChecks
{
    internal static async Task RunAsync(string entry, string worker)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(15));
        var stop = timeout.Token;
        using var guest = new BackendClient(entry);
        using var secondSession = new BackendClient(worker);
        using var emailClient = new BackendClient(worker);

        var guestKey = BackendClient.CreateGuestKey();
        await ExpectStatusAsync(guest.LoginGuestAsync(guestKey, stop: stop), HttpStatusCode.Unauthorized);
        await guest.LoginGuestAsync(guestKey, "Guest explorer", stop);
        var original = guest.Session ?? throw new InvalidOperationException("Guest login did not establish a session.");
        var profile = await guest.AccountAsync(stop);
        if (!original.Guest || !profile.Guest || profile.Id != original.Id || profile.Username is not null)
            throw new InvalidOperationException("The guest session and account did not describe the same guest account.");

        await secondSession.LoginGuestAsync(guestKey, stop: stop);
        if (secondSession.Session is not { Guest: true } restored || restored.Id != original.Id || restored.AccessToken == original.AccessToken)
            throw new InvalidOperationException("A second host could not reopen the original guest account into a distinct session.");

        var template = (await guest.TemplatesAsync(stop)).First(template => !template.RequiresAcquisition);
        var character = await guest.CreateCharacterAsync("Guest explorer", template.Key, stop);
        var inventory = await guest.InventoryAsync(character.Id, stop);
        var saved = await guest.WriteStorageAsync("preferences", "guest-upgrade",
            JsonSerializer.SerializeToElement(new { checkpoint = 7 }), stop: stop);

        var taken = Guid.NewGuid().ToString("N");
        var username = Guid.NewGuid().ToString("N");
        var email = $"{username}@example.test";
        var password = Guid.NewGuid().ToString("N");
        await emailClient.RegisterAsync(taken, "Registered explorer", password, stop: stop);
        await ExpectStatusAsync(guest.UpgradeGuestAsync(guestKey, taken, password, stop: stop), HttpStatusCode.Conflict);
        if (!(await guest.AccountAsync(stop)).Guest)
            throw new InvalidOperationException("An occupied address changed the guest account.");

        var upgraded = await guest.UpgradeGuestAsync(guestKey, username, password, email, stop);
        if (upgraded.Id != original.Id || upgraded.Username != username || upgraded.Guest || guest.Session is not { Guest: false } current ||
            current.AccessToken != original.AccessToken || current.RefreshToken != original.RefreshToken)
            throw new InvalidOperationException("Upgrade did not preserve the account and active session.");
        if (await guest.UpgradeGuestAsync(guestKey, username, password, email, stop) != upgraded)
            throw new InvalidOperationException("Retrying the same upgrade changed the resulting account.");
        await ExpectStatusAsync(secondSession.AccountAsync(stop), HttpStatusCode.Unauthorized);
        await ExpectStatusAsync(secondSession.LoginGuestAsync(guestKey, stop: stop), HttpStatusCode.Unauthorized);

        await emailClient.LoginAsync(username, password, stop);
        if (emailClient.Session is not { Guest: false } emailSession || emailSession.Id != original.Id ||
            await emailClient.AccountAsync(stop) != upgraded)
            throw new InvalidOperationException("Username sign-in on the other host did not reopen the original account.");
        var loaded = (await emailClient.CharactersAsync(stop)).Single();
        var storage = await emailClient.ReadStorageAsync(saved.Collection, saved.Key, stop: stop);
        var assets = await emailClient.InventoryAsync(character.Id, stop);
        if (loaded.Id != character.Id || loaded.Revision != character.Revision ||
            loaded.Save?.Data.GetRawText() != character.Save?.Data.GetRawText() || storage.OwnerId != original.Id ||
            storage.Revision != saved.Revision || storage.Value.GetProperty("checkpoint").GetInt32() != 7 ||
            assets.Currencies.Count != inventory.Currencies.Count ||
            inventory.Currencies.Any(balance => !assets.Currencies.TryGetValue(balance.Key, out var actual) || actual != balance.Value) ||
            !assets.Items.SequenceEqual(inventory.Items))
            throw new InvalidOperationException("The upgraded account lost character, storage or inventory data.");

        var proof = await emailClient.EmailVerificationAsync(stop);
        if (proof.Verified || proof.VerifiedAt is not null)
            throw new InvalidOperationException("The account reported its email as verified before a valid proof.");
        if (!proof.Available)
            await ExpectStatusAsync(emailClient.RequestEmailVerificationAsync(stop), HttpStatusCode.ServiceUnavailable);
        await ExpectStatusAsync(emailClient.ConfirmEmailAsync(BackendClient.CreateGuestKey(), stop), HttpStatusCode.BadRequest);
        if (await emailClient.EmailVerificationAsync(stop) != proof)
            throw new InvalidOperationException("An invalid email proof changed the account's verification status.");
        Console.WriteLine("C# guest continuation, in-place upgrade, session revocation, storage and email proof verified across hosts.");
    }

    private static async Task ExpectStatusAsync(Task request, HttpStatusCode status)
    {
        try { await request; }
        catch (BackendException error) when (error.Status == status) { return; }
        throw new InvalidOperationException($"Expected HTTP {(int)status} from the account operation.");
    }
}
