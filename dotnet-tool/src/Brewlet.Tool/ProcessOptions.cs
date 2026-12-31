namespace Brewlet.Tool;

/// <summary>The launch descriptor's process settings when the tool writes the descriptor.</summary>
/// <param name="Command">Tokens after the runtime image ENTRYPOINT and before the entry assembly; empty by default.</param>
/// <param name="Arguments">Application arguments after the entry assembly.</param>
/// <param name="WorkingDirectory">Absolute working directory, <c>/app</c> by default.</param>
/// <param name="Environment">Ordered environment defaults stored in the image (never secrets).</param>
internal sealed record ProcessOptions(
    IReadOnlyList<string> Command,
    IReadOnlyList<string> Arguments,
    string WorkingDirectory,
    IReadOnlyList<KeyValuePair<string, string>> Environment)
{
    public static ProcessOptions Default { get; } = new([], [], "/app", []);
}
