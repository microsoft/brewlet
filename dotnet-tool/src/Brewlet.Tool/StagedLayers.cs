namespace Brewlet.Tool;

/// <summary>The directories handed to <c>brewlet build --layer</c>; both map to <c>/app</c>.</summary>
/// <param name="Application">The application's own files.</param>
/// <param name="Dependencies">Package assets, or null when the application has none.</param>
internal sealed record StagedLayers(string Application, string? Dependencies);
