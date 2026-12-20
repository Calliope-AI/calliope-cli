"""Piezas de la plantilla «Oracle a Calliope». El punto de entrada es ../cargar.py."""


class ErrorPlantilla(Exception):
    """Fallo con un mensaje pensado para quien administra la carga y su código de salida."""

    def __init__(self, mensaje: str, codigo: int = 2):
        super().__init__(mensaje)
        self.codigo = codigo
