import ctypes
import os

# The local LibreOfficeKit hook initializes VCL and UNO without an IPC listener.
library = ctypes.CDLL('/usr/lib/libreoffice/program/libsofficeapp.so', mode=ctypes.RTLD_GLOBAL)
hook = library.libreofficekit_hook_2
hook.argtypes = (ctypes.c_char_p, ctypes.c_char_p)
hook.restype = ctypes.c_void_p
profile = ('file://' + os.environ['HOME']).encode('utf-8')
if not hook(b'/usr/lib/libreoffice/program', profile):
    raise RuntimeError('Office initialization failed')

import uno
import unohelper
from com.sun.star.beans import PropertyValue
from com.sun.star.io import XOutputStream


def property_value(name, value):
    item = PropertyValue()
    item.Name = name
    item.Value = value
    return item


class OutputStream(unohelper.Base, XOutputStream):
    def writeBytes(self, data):
        view = memoryview(data.value)
        while view:
            written = os.write(4, view)
            if written <= 0:
                raise OSError('Office output write failed')
            view = view[written:]

    def flush(self):
        pass

    def closeOutput(self):
        pass


context = uno.getComponentContext()
desktop = context.ServiceManager.createInstanceWithContext('com.sun.star.frame.Desktop', context)
document = desktop.loadComponentFromURL('file:///proc/self/fd/3', '_blank', 0, (
    property_value('Hidden', True),
    property_value('ReadOnly', True),
    property_value('MacroExecutionMode', uno.getConstantByName('com.sun.star.document.MacroExecMode.NEVER_EXECUTE')),
    property_value('UpdateDocMode', uno.getConstantByName('com.sun.star.document.UpdateDocMode.NO_UPDATE')),
))
if not document:
    raise RuntimeError('Office document could not be loaded')

try:
    filters = (
        ('com.sun.star.text.TextDocument', 'writer_pdf_Export'),
        ('com.sun.star.sheet.SpreadsheetDocument', 'calc_pdf_Export'),
        ('com.sun.star.presentation.PresentationDocument', 'impress_pdf_Export'),
    )
    export_filter = next((name for service, name in filters if document.supportsService(service)), None)
    if export_filter is None:
        raise RuntimeError('Unsupported Office document')
    document.storeToURL('private:stream', (
        property_value('FilterName', export_filter),
        property_value('OutputStream', OutputStream()),
    ))
finally:
    document.close(True)
