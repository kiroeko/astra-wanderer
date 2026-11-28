using System.Text.Json;
using Astra.Network;

internal static class ChatDeliveryChecks
{
    internal static async Task RunAsync()
    {
        using var deadline = new CancellationTokenSource(TimeSpan.FromSeconds(15));
        var stop = deadline.Token;
        var input = JsonSerializer.Deserialize<string[]>(await Console.In.ReadLineAsync(stop) ?? "")
            ?? throw new InvalidDataException("Missing chat delivery fixture.");
        if (input.Length != 4)
            throw new InvalidDataException("Invalid chat delivery fixture.");
        using var client = new BackendClient(input[0]);
        await client.LoginAsync(input[1], input[2], stop);
        await using var feed = client.ChatChannelLiveAsync("direct", input[3], BackendChatDeliveryMode.Temporary, stop: stop).GetAsyncEnumerator(stop);
        if (!await feed.MoveNextAsync() || feed.Current is not BackendChatPresenceUpdate.Snapshot { Delivery: "temporary", SubscriptionId: { } id })
            throw new InvalidDataException("The typed chat connection did not return its subscription.");

        var request = Guid.NewGuid().ToString("N");
        const string greeting = "temporary from SDK";
        var sent = await client.SendChatChannelAsync("direct", input[3], id, greeting, request, stop: stop);
        var retried = await client.SendChatChannelAsync("direct", input[3], id, greeting, request, stop: stop);
        if (sent.Persistent || sent.MessageId != 0 || sent.Sequence == 0 || sent != retried)
            throw new InvalidDataException("The C# temporary chat receipt changed on retry.");
        Console.WriteLine("CHAT_READY");
        var messages = new List<BackendChatDelivery>(2);
        while (await feed.MoveNextAsync())
        {
            if (feed.Current is not BackendChatPresenceUpdate.Messages batch)
                continue;
            messages.AddRange(batch.Entries);
            if (messages.Count < 2)
                continue;
            if (messages.ToArray() is not [
                { Persistent: false, Message: { Id: 0, Body: greeting, Scope: "direct" } } temporary,
                { Persistent: true, Message: { Id: > 0, Body: "persistent from other host" } } persistent
            ] || temporary.Sequence != sent.Sequence || persistent.Sequence != temporary.Sequence + 1)
                throw new InvalidDataException("The C# chat feed changed content, persistence, or order.");
            var history = await client.ChatHistoryAsync("direct", input[3], stop: stop);
            if (history is not [{ Body: "persistent from other host" } saved] || saved.Id != persistent.Message.Id)
                throw new InvalidDataException("The chat history included temporary messages.");
            Console.WriteLine("CHAT_RECEIVED");
            return;
        }
        throw new EndOfStreamException("The chat connection closed before ordered delivery.");
    }
}
